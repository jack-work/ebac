package figaro

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/jkrpc"

	"github.com/gluck/ebac/internal/figclient"
)

// Connections (#100, 12-01). figarod answers each connection
// SERIALLY (jkrpc's server handles one request at a time per connection), and
// every connection it holds costs it a reader, buffers and a follower. ebac
// used to dial one connection per form id it ever touched and one per follow:
// ebacd held ~1,230 and each `ebac ls -j` 380-670, 2,266 of figarod's 2,380.
//
// A Figaro now holds a FIXED set, whatever the number of forms:
//   - the angelus connection (Angelus): list, attach, create;
//   - CallConns call connections carrying every call on an aria or form, by
//     id (figaro >= 0.48 routes on the id in the params), spread so that one
//     slow call does not queue the rest behind it;
//   - ONE follow connection carrying every FollowForm, its form.delta pushes
//     routed back by aria_id.
//
// A connection that dies is dropped and redialled on next use.

// DefaultCallConns is a CLI's call pool: with the angelus connection, two.
const DefaultCallConns = 1

// Node is one aria or form, reached over the shared call connections.
type Node struct {
	f  *Figaro
	id string
}

// ID is the aria or form this node addresses.
func (n *Node) ID() string { return n.id }

func (n *Node) call(ctx context.Context, method string, params, result any) error {
	cli, err := n.f.callConn()
	if err != nil {
		return err
	}
	raw, err := rpc.WithCaller(params, rpc.CallerFromEnv(), rpc.CallerRefFromEnv())
	if err != nil {
		return err
	}
	if raw, err = rpc.WithAria(raw, n.id); err != nil {
		return err
	}
	err = cli.Call(ctx, method, raw, result)
	n.f.dropIfDead(ctx, cli, err)
	return err
}

// Form reads the node's own form.
func (n *Node) Form(ctx context.Context) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	if err := n.call(ctx, rpc.MethodForm, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// FormSince reads the patches after version since.
func (n *Node) FormSince(ctx context.Context, since uint64) (*rpc.FormResponse, error) {
	var resp rpc.FormResponse
	if err := n.call(ctx, rpc.MethodForm, rpc.FormRequest{Since: since}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Set applies patch if the form is still at ifVersion (0: any).
func (n *Node) Set(ctx context.Context, patch rpc.FormPatch, ifVersion uint64) (*rpc.SetResponse, error) {
	var resp rpc.SetResponse
	if err := n.call(ctx, rpc.MethodSet, rpc.SetRequest{Patch: patch, IfVersion: ifVersion}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// Qua submits a prompt; it does not wait for the turn.
func (n *Node) Qua(ctx context.Context, text string, cb *rpc.FormInput) (int, bool, error) {
	var resp rpc.QuaResponse
	err := n.call(ctx, rpc.MethodQua, rpc.QuaRequest{Text: text, Form: cb}, &resp)
	return resp.Cursor, resp.Active, err
}

// Cast points the node (an aria) at a role form.
func (n *Node) Cast(ctx context.Context, req rpc.CastRequest) (*rpc.CastResponse, error) {
	var resp rpc.CastResponse
	if err := n.call(ctx, rpc.MethodCast, req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// dial opens one connection to the daemon's door, audited like every other.
func (f *Figaro) dial(onNotify jkrpc.NotifyFunc) (*jkrpc.Client, error) {
	if f.epErr != nil {
		return nil, f.epErr
	}
	conn, err := transport.DialWith(f.ep, auditTap)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", figclient.Describe(f.ep), err)
	}
	return jkrpc.NewClient(conn, onNotify), nil
}

// callConn hands out the call connections in turn, dialling an empty slot.
func (f *Figaro) callConn() (*jkrpc.Client, error) {
	n := f.CallConns
	if n < 1 {
		n = 1
	}
	f.mu.Lock()
	if len(f.calls) != n {
		calls := make([]*jkrpc.Client, n)
		copy(calls, f.calls)
		for _, c := range f.calls[min(len(f.calls), n):] {
			if c != nil {
				_ = c.Close()
			}
		}
		f.calls = calls
	}
	i := int(f.next % uint64(n))
	f.next++
	if c := f.calls[i]; c != nil {
		f.mu.Unlock()
		return c, nil
	}
	f.mu.Unlock()
	c, err := f.dial(nil)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < len(f.calls) && f.calls[i] == nil {
		f.calls[i] = c
		return c, nil
	}
	// Another caller filled the slot while this one dialled: use theirs.
	_ = c.Close()
	if i < len(f.calls) && f.calls[i] != nil {
		return f.calls[i], nil
	}
	return nil, fmt.Errorf("call connection %d: pool resized under the dial", i)
}

// dropIfDead empties the slot of a call connection that has closed, or whose
// call failed on the wire (not an answer from the daemon, not the caller's
// own deadline), so the next call redials instead of failing on it forever.
// The read loop may not have seen the close yet when a write already broke.
func (f *Figaro) dropIfDead(ctx context.Context, c *jkrpc.Client, err error) {
	wire := Unavailable(err) && ctx.Err() == nil
	select {
	case <-c.Done():
	default:
		if !wire {
			return
		}
		_ = c.Close()
	}
	f.mu.Lock()
	for i, have := range f.calls {
		if have == c {
			f.calls[i] = nil
		}
	}
	f.mu.Unlock()
}

// follows is the one follow connection and who listens on it, by form id.
type follows struct {
	cli  *jkrpc.Client
	subs map[string]map[uint64]*sub
}

type sub struct {
	on   func(json.RawMessage)
	done chan struct{}
	once sync.Once
}

func (s *sub) end() { s.once.Do(func() { close(s.done) }) }

var subSeq atomic.Uint64

// followConn returns the follow connection, dialling it if there is none.
// When it dies every follow on it ends (done closes); the next FollowForm
// dials a fresh one.
func (f *Figaro) followConn() (*jkrpc.Client, error) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	if f.fol.cli != nil {
		select {
		case <-f.fol.cli.Done():
		default:
			return f.fol.cli, nil
		}
	}
	cli, err := f.dial(f.routeDelta)
	if err != nil {
		return nil, err
	}
	f.fol.cli = cli
	go func() {
		<-cli.Done()
		f.fmu.Lock()
		var ended []*sub
		if f.fol.cli == cli {
			for _, byID := range f.fol.subs {
				for _, s := range byID {
					ended = append(ended, s)
				}
			}
			f.fol.subs = map[string]map[uint64]*sub{}
			f.fol.cli = nil
		}
		f.fmu.Unlock()
		for _, s := range ended {
			s.end()
		}
	}()
	return cli, nil
}

// routeDelta hands a push to the follows of the form it names. It runs on the
// connection's read loop: the handlers it calls must not block.
func (f *Figaro) routeDelta(method string, params json.RawMessage) {
	switch method {
	case rpc.MethodFormDelta:
		id := rpc.AriaOf(params)
		var d struct {
			AriaID string `json:"aria_id"`
		}
		if json.Unmarshal(params, &d) == nil && d.AriaID != "" {
			id = d.AriaID
		}
		f.fmu.Lock()
		var ons []func(json.RawMessage)
		for _, s := range f.fol.subs[id] {
			ons = append(ons, s.on)
		}
		f.fmu.Unlock()
		for _, on := range ons {
			on(params)
		}
	case rpc.MethodAriaClosed:
		id := rpc.AriaOf(params)
		f.fmu.Lock()
		byID := f.fol.subs[id]
		delete(f.fol.subs, id)
		f.fmu.Unlock()
		for _, s := range byID {
			s.end()
		}
	}
}

func (f *Figaro) addSub(id string, s *sub) uint64 {
	k := subSeq.Add(1)
	f.fmu.Lock()
	if f.fol.subs == nil {
		f.fol.subs = map[string]map[uint64]*sub{}
	}
	if f.fol.subs[id] == nil {
		f.fol.subs[id] = map[uint64]*sub{}
	}
	f.fol.subs[id][k] = s
	f.fmu.Unlock()
	return k
}

// removeSub drops one follow; last reports whether none is left on id.
func (f *Figaro) removeSub(id string, k uint64) (last bool) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	byID, ok := f.fol.subs[id]
	if !ok {
		return false
	}
	if _, ok := byID[k]; !ok {
		return false
	}
	delete(byID, k)
	if len(byID) == 0 {
		delete(f.fol.subs, id)
		return true
	}
	return false
}

func (f *Figaro) closeConns() {
	f.mu.Lock()
	calls := f.calls
	f.calls = nil
	f.mu.Unlock()
	for _, c := range calls {
		if c != nil {
			_ = c.Close()
		}
	}
	f.fmu.Lock()
	cli := f.fol.cli
	f.fmu.Unlock()
	if cli != nil {
		_ = cli.Close() // its watcher ends every follow
	}
}
