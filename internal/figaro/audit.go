package figaro

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sync"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/sdk"
)

// RPC audit (access table v2, piece 4c, INTERIM figaro#47): while uid ebac
// holds a broad grant on the figaro daemon, every RPC it makes is logged as
// one line, method and target, never a payload, so misuse would be visible.
// On with EBAC_RPC_AUDIT=1 (the units set it); off for an operator's CLI.
//
// Two sides, because the SDK taps only per-aria connections: auditTap parses
// each request written on an aria's connection; daemon-level calls (attach,
// create, form.create, kill, fork, list) log through auditRPC at their call
// sites in figaro.go, formstate.go and lease.go.

var (
	auditMu  sync.Mutex
	auditOut io.Writer = auditWriter()
	// rpcCount counts every RPC this process made, by method, audit on or
	// off (#156): a verb that must stay cheap reads it and logs its bill.
	rpcCount = map[string]int{}
)

// RPCCounts is a copy of this process's RPC tally by method.
func RPCCounts() map[string]int {
	auditMu.Lock()
	defer auditMu.Unlock()
	out := make(map[string]int, len(rpcCount))
	for m, n := range rpcCount {
		out[m] = n
	}
	return out
}

func auditWriter() io.Writer {
	if os.Getenv("EBAC_RPC_AUDIT") == "1" {
		return os.Stderr
	}
	return nil
}

func auditRPC(method, target string) {
	auditMu.Lock()
	defer auditMu.Unlock()
	rpcCount[method]++
	if auditOut == nil {
		return
	}
	if target == "" {
		target = "-"
	}
	fmt.Fprintf(auditOut, "figaro-rpc %s %s\n", method, target)
}

// AuditTo redirects the audit to w (nil: off) and returns the undo. For
// tests that count reads; a connection is tapped only if dialled after it.
func AuditTo(w io.Writer) func() {
	auditMu.Lock()
	defer auditMu.Unlock()
	prev := auditOut
	auditOut = w
	return func() {
		auditMu.Lock()
		defer auditMu.Unlock()
		auditOut = prev
	}
}

// auditTap wraps an aria connection: jkrpc encodes one JSON message per
// Write, so each Write is one request. Only the method and the aria id are
// read; the params are never logged. It always wraps: the tally counts with
// the audit log off.
func auditTap(c net.Conn) net.Conn {
	return &auditConn{Conn: c}
}

type auditConn struct{ net.Conn }

func (a *auditConn) Write(p []byte) (int, error) {
	var m struct {
		Method string                     `json:"method"`
		Params map[string]json.RawMessage `json:"params"`
	}
	if json.Unmarshal(p, &m) == nil && m.Method != "" {
		var target string
		_ = json.Unmarshal(m.Params[rpc.AriaKey], &target)
		auditRPC(m.Method, target)
	}
	return a.Conn.Write(p)
}

// auditAng logs one daemon-level call and hands back the client, so a call
// site reads auditAng(method, target, ang).Method(...).
func AuditAng(method, target string, ang *sdk.Angelus) *sdk.Angelus {
	auditRPC(method, target)
	return ang
}
