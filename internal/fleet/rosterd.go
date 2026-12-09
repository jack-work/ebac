package fleet

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/jack-work/ebac/internal/sched"
)

// ebacd's roster endpoint (#102). ebacd rebuilds the roster after each listing of
// its own (every minute) and answers `ebac ls` and `ebac show` from it over a
// unix socket in its state directory, so neither lists figaro nor reads every
// critic form per run (each `ebac ls -j` cost figarod 10-20 CPU-s on 12-01).
//
// The endpoint is read-only: it answers the roster and a critic's form id, and
// nothing else. It answers ebacd's own uid only (SO_PEERCRED): every caller
// reaches ebac through the `ebac` wrapper (sudo -u ebac), so the CLI is uid
// ebac too. A sandboxed plugin runs as the same uid, so the uid alone does
// not keep it out (review B1): the endpoint sits in its own directory (<state
// root>-endpoint, 0700), registered as the roster-endpoint grant, which no plugin
// needs, so the plugin sandbox hides it. (A user-namespace check cannot do
// it: ebacd's unit already runs in a private user namespace, the implicit
// PrivateUsers= of a hardened user-manager unit, so the CLI never shares
// ebacd's.) The socket is 0600. Its path is fixed under the state
// root, never a flag (the sudo endpoint refuses arguments that pick a socket).

// RosterSockName is the endpoint's file in its directory.
const RosterSockName = "ebacd.sock"

// RosterDir is the endpoint's own directory beside state root root.
func RosterDir(root string) string { return filepath.Clean(root) + "-endpoint" }

// RosterSock is the endpoint's path for state root root.
func RosterSock(root string) string { return filepath.Join(RosterDir(root), RosterSockName) }

// RosterReply is the endpoint's answer to one request.
type RosterReply struct {
	Error   string        `json:"error,omitempty"`
	BuiltAt time.Time     `json:"built_at"`
	Summary RosterSummary `json:"summary"`
	Critics []RosterRow   `json:"critics,omitempty"`
	Form    string        `json:"form,omitempty"`
	// Entry is the critic's live place in ebacd's schedule (op form): what
	// ebac show prints its next due from without reading another form.
	Entry *sched.Entry `json:"entry,omitempty"`
}

type rosterReq struct {
	Op     string `json:"op"`               // "roster" | "form"
	Critic string `json:"critic,omitempty"` // op form: the critic's name
}

// RosterServer holds ebacd's last roster and answers the endpoint.
type RosterServer struct {
	// UID is the only peer uid answered (ebacd's own).
	UID int
	// Entries is the scheduler's live schedule (sched.Scheduler.Snapshot);
	// nil: the form op answers no entry.
	Entries func() map[string]sched.Entry

	mu    sync.Mutex
	built time.Time
	rows  []RosterRow
	sum   RosterSummary
	forms map[string]string // critic name -> its form id
}

// Set replaces the roster with one built at at; forms maps each critic name
// to its form.
func (r *RosterServer) Set(rows []RosterRow, sum RosterSummary, forms map[string]string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows, r.sum, r.forms, r.built = rows, sum, forms, at
}

func (r *RosterServer) answer(q rosterReq) RosterReply {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.built.IsZero() {
		return RosterReply{Error: "ebacd has not built its roster yet (it does after its first listing)"}
	}
	switch q.Op {
	case "roster":
		return RosterReply{BuiltAt: r.built, Summary: r.sum, Critics: r.rows}
	case "form":
		id, ok := r.forms[q.Critic]
		if !ok {
			return RosterReply{BuiltAt: r.built, Error: fmt.Sprintf("ebacd's roster (built %s) has no critic %q", r.built.UTC().Format(time.RFC3339), q.Critic)}
		}
		rep := RosterReply{BuiltAt: r.built, Form: id}
		if r.Entries != nil {
			if e, ok := r.Entries()[q.Critic]; ok {
				rep.Entry = &e
			}
		}
		return rep
	}
	return RosterReply{Error: fmt.Sprintf("unknown op %q", q.Op)}
}

// Listen opens the endpoint at path in its 0700 directory: an endpoint another
// process still answers on is refused (never unlinked under it); a stale
// socket file is replaced; the new one is 0600.
func (r *RosterServer) Listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return nil, fmt.Errorf("%s: another ebacd answers on this endpoint", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve answers connections on ln until ctx ends: one request line, one
// reply line, per connection.
func (r *RosterServer) Serve(ctx context.Context, ln net.Listener) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go r.serveConn(c)
	}
}

func (r *RosterServer) serveConn(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	enc := json.NewEncoder(c)
	// The request is read first, so a refusal is always the reply the
	// client reads, never a write into a closed connection.
	line, err := bufio.NewReader(io.LimitReader(c, 4096)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	cred, err := peerCred(c)
	if err != nil {
		_ = enc.Encode(RosterReply{Error: "peer credentials: " + err.Error()})
		return
	}
	if int(cred.Uid) != r.UID {
		_ = enc.Encode(RosterReply{Error: fmt.Sprintf("uid %d refused: ebacd's roster answers uid %d only (run ebac through its wrapper)", cred.Uid, r.UID)})
		return
	}
	var q rosterReq
	if err := json.Unmarshal(line, &q); err != nil {
		_ = enc.Encode(RosterReply{Error: "bad request: " + err.Error()})
		return
	}
	_ = enc.Encode(r.answer(q))
}

// peerCred is the process at the other end of a unix connection.
func peerCred(c net.Conn) (*syscall.Ucred, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return nil, fmt.Errorf("not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if credErr != nil {
		return nil, credErr
	}
	return cred, nil
}

// ErrNoRosterEndpoint: ebacd's endpoint could not be reached (ebacd down, or not yet
// listening). The caller says so and names --live; it never falls back.
var ErrNoRosterEndpoint = errors.New("ebacd's roster endpoint is not answering (is ebacd running? --live reads the forms instead)")

func ask(ctx context.Context, path string, q rosterReq) (RosterReply, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return RosterReply{}, fmt.Errorf("%w: %v", ErrNoRosterEndpoint, err)
	}
	defer c.Close()
	dl := time.Now().Add(10 * time.Second)
	if t, ok := ctx.Deadline(); ok && t.Before(dl) {
		dl = t
	}
	_ = c.SetDeadline(dl)
	b, _ := json.Marshal(q)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return RosterReply{}, fmt.Errorf("%w: %v", ErrNoRosterEndpoint, err)
	}
	var rep RosterReply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		return RosterReply{}, fmt.Errorf("%w: %v", ErrNoRosterEndpoint, err)
	}
	if rep.Error != "" {
		return rep, errors.New(rep.Error)
	}
	return rep, nil
}

// AskRoster is ebacd's roster as of rep.BuiltAt.
func AskRoster(ctx context.Context, path string) (RosterReply, error) {
	return ask(ctx, path, rosterReq{Op: "roster"})
}

// AskEntry is critic name's live place in ebacd's schedule (nil: not scheduled).
func AskEntry(ctx context.Context, path, name string) (*sched.Entry, error) {
	rep, err := ask(ctx, path, rosterReq{Op: "form", Critic: name})
	if err != nil {
		return nil, err
	}
	return rep.Entry, nil
}

// AskForm is the form ebacd's roster holds for critic name.
func AskForm(ctx context.Context, path, name string) (string, error) {
	rep, err := ask(ctx, path, rosterReq{Op: "form", Critic: name})
	if err != nil {
		return "", err
	}
	return rep.Form, nil
}
