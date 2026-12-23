// Package figarotest is a fake figaro endpoint for tests: a unix socket that
// COUNTS the connections dialled to it (#100: ebac dialled one per form) and
// answers what ebac calls (list, attach, form, set, follow, unfollow). Like
// figarod (jkrpc's server), it answers each connection's requests one at a
// time.
package figarotest

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/jkrpc"
)

const formVersion = 7

type Angelus struct {
	Sock string

	// Rows answers figaro.list; OnForm, when set, runs inside each
	// figaro.form before it answers (on the serving connection's goroutine).
	Rows   []rpc.FigaroInfoResponse
	OnForm func(id string)
	// ListGate, when set, holds every figaro.list until it is closed (a
	// listing still in flight).
	ListGate chan struct{}
	// Refuse answers figaro.form on these ids with an error of this text
	// (the daemon answering, not the wire failing).
	Refuse map[string]string
	// Forms answers figaro.form on these ids with this snapshot (a JSON
	// object of the form's keys); any other id answers a critic named for it.
	// Every form is at formVersion, and a read since it answers the patches
	// in Since.
	Forms map[string]string
	Since map[string][]rpc.FormVersionedPatch

	mu        sync.Mutex
	calls     map[string]int // method -> calls
	reads     map[string]int // form id -> figaro.form calls
	dials     int
	attaches  map[string]int
	conns     []net.Conn
	followers map[string][]*jkrpc.Server
	unfollows []string
}

// New listens on a short socket path (a unix path is capped at 108 bytes, so
// never under t.TempDir's long test-named one).
func New(t *testing.T) *Angelus {
	t.Helper()
	dir, err := os.MkdirTemp("", "fa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	a := &Angelus{Sock: filepath.Join(dir, "s"), attaches: map[string]int{}, calls: map[string]int{}, reads: map[string]int{}, followers: map[string][]*jkrpc.Server{}}
	ln, err := net.Listen("unix", a.Sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			a.mu.Lock()
			a.dials++
			a.conns = append(a.conns, c)
			a.mu.Unlock()
			t.Cleanup(func() { c.Close() })
			go a.serve(c)
		}
	}()
	return a
}

func (a *Angelus) serve(c net.Conn) {
	var srv *jkrpc.Server
	srv = jkrpc.NewServer(jkrpc.NewConn(c), a.counted(map[string]jkrpc.HandlerFunc{
		rpc.MethodList: func(context.Context, json.RawMessage) (any, error) {
			if a.ListGate != nil {
				<-a.ListGate
			}
			return rpc.ListResponse{Figaros: a.Rows}, nil
		},
		rpc.MethodAttach: func(_ context.Context, p json.RawMessage) (any, error) {
			id := rpc.AriaOf(p)
			a.mu.Lock()
			a.attaches[id]++
			a.mu.Unlock()
			return rpc.AttachResponse{FigaroID: id}, nil
		},
		rpc.MethodForm: func(_ context.Context, p json.RawMessage) (any, error) {
			id := rpc.AriaOf(p)
			if msg, ok := a.Refuse[id]; ok {
				return nil, &jkrpc.Error{Code: -32000, Message: msg}
			}
			if a.OnForm != nil {
				a.OnForm(id)
			}
			a.mu.Lock()
			a.reads[id]++
			a.mu.Unlock()
			var req rpc.FormRequest
			if json.Unmarshal(p, &req) == nil && req.Since == formVersion {
				return rpc.FormResponse{Version: formVersion, Delta: true, Patches: a.Since[id]}, nil
			}
			if snap, ok := a.Forms[id]; ok {
				return json.RawMessage(fmt.Sprintf(`{"snapshot":%s,"version":7}`, snap)), nil
			}
			return json.RawMessage(fmt.Sprintf(`{"snapshot":{"name":%q,"kind":"ebac.critic","critic":{"name":%q}},"version":7}`, id, id)), nil
		},
		rpc.MethodSet: func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil },
		rpc.MethodFollow: func(_ context.Context, p json.RawMessage) (any, error) {
			id := rpc.AriaOf(p)
			a.mu.Lock()
			a.followers[id] = append(a.followers[id], srv)
			a.mu.Unlock()
			return rpc.FollowResponse{OK: true, FigaroID: id}, nil
		},
		rpc.MethodUnfollow: func(_ context.Context, p json.RawMessage) (any, error) {
			id := rpc.AriaOf(p)
			a.mu.Lock()
			a.unfollows = append(a.unfollows, id)
			var keep []*jkrpc.Server
			for _, s := range a.followers[id] {
				if s != srv {
					keep = append(keep, s)
				}
			}
			a.followers[id] = keep
			a.mu.Unlock()
			return map[string]any{"released": true}, nil
		},
	}))
	_ = srv.Serve(context.Background())
}

// counted wraps every handler to count its calls by method.
func (a *Angelus) counted(hs map[string]jkrpc.HandlerFunc) map[string]jkrpc.HandlerFunc {
	out := make(map[string]jkrpc.HandlerFunc, len(hs))
	for m, h := range hs {
		out[m] = func(ctx context.Context, p json.RawMessage) (any, error) {
			a.mu.Lock()
			a.calls[m]++
			a.mu.Unlock()
			return h(ctx, p)
		}
	}
	return out
}

// Calls is how many times method was called.
func (a *Angelus) Calls(method string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[method]
}

// Reads is how many times form id was read (figaro.form).
func (a *Angelus) Reads(id string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reads[id]
}

// Push commits a patch on form id: every connection following it gets a
// form.delta naming it.
func (a *Angelus) Push(id, key string) {
	a.notify(id, rpc.MethodFormDelta, fmt.Sprintf(
		`{"schema":1,"aria_id":%q,"version":8,"patch":{"object":{"Set":{%q:1}}}}`, id, key))
}

// PushStray sends a form.delta naming id to every connection that follows
// ANY form: a push the client must route to nobody unless it follows id.
func (a *Angelus) PushStray(id, key string) {
	a.mu.Lock()
	seen := map[*jkrpc.Server]bool{}
	var subs []*jkrpc.Server
	for _, ss := range a.followers {
		for _, s := range ss {
			if !seen[s] {
				seen[s] = true
				subs = append(subs, s)
			}
		}
	}
	a.mu.Unlock()
	for _, s := range subs {
		_ = s.Notify(rpc.MethodFormDelta, json.RawMessage(fmt.Sprintf(
			`{"schema":1,"aria_id":%q,"version":8,"patch":{"object":{"Set":{%q:1}}}}`, id, key)))
	}
}

// Closed tells every follower of id that figaro closed it (figaro.closed).
func (a *Angelus) Closed(id string) {
	a.notify(id, rpc.MethodAriaClosed, fmt.Sprintf(`{%q:%q}`, rpc.AriaKey, id))
}

func (a *Angelus) notify(id, method, params string) {
	a.mu.Lock()
	subs := append([]*jkrpc.Server(nil), a.followers[id]...)
	a.mu.Unlock()
	for _, s := range subs {
		_ = s.Notify(method, json.RawMessage(params))
	}
}

// Dialled is how many connections were ever opened to the endpoint.
func (a *Angelus) Dialled() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dials
}

// Attaches is how many times id was attached.
func (a *Angelus) Attaches(id string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attaches[id]
}

// Unfollows are the ids unfollowed, in order.
func (a *Angelus) Unfollows() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.unfollows...)
}

// DropAll closes every connection the endpoint holds (a daemon restart).
func (a *Angelus) DropAll() {
	a.mu.Lock()
	conns := a.conns
	a.conns = nil
	a.followers = map[string][]*jkrpc.Server{}
	a.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// FormIDs are n distinct form ids.
func FormIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("%032x", 0xf000+i)
	}
	return ids
}
