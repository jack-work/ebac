package figaro

import (
	"context"
	"errors"

	"github.com/jack-work/figaro/api/rpc"
	"github.com/jack-work/figaro/sdk"
)

// Listing the store (figaro.list, global) answers with every aria and form
// figaro holds: several MB, and it grows with the store. The daemon queues a
// connection's answers in an outbox it caps at 16 MiB (figaro >= 0.103) and
// drops a connection that passes the cap. ebacd lists from several places at
// once (the critic listing, the census, lease renewals), all on the ONE
// angelus connection: three answers of ~6.5 MB in flight passed the cap,
// the daemon dropped the connection every minute, the guard then closed every
// connection (follows included) and every follow was dialled again.
//
// ListGlobal therefore keeps one listing in flight per Figaro: a caller that
// arrives while one is running waits for it and shares its answer. A caller
// that arrives after it has answered lists anew (an answer is never reused
// later: callers count on a listing taken after they asked). Each caller
// gets its own copy of the row slice; a row's inner slices and maps are
// shared, and callers only read them. A form or aria this Figaro mints or
// kills ends the sharing (listChanged): a listing started before it is not
// handed to a caller after it, who waits for it to end and then lists anew,
// so mint-if-none-found and read-after-mint see their own change and two
// listings are never in flight at once.

type listing struct {
	gen  uint64 // f.listGen when it was started
	done chan struct{}
	resp *rpc.ListResponse
	err  error

	joined int
}

// ListGlobal lists every aria and form (figaro.list, global), sharing one
// listing among concurrent callers (see above).
func (f *Figaro) ListGlobal(ctx context.Context) (*rpc.ListResponse, error) {
	for {
		f.lmu.Lock()
		l := f.list
		if l != nil && l.gen != f.listGen {
			// Started before this Figaro changed the store: its answer is not
			// ours, but it still holds the connection. Wait for it, then list
			// (never two listings in flight at once: that is the bound).
			select {
			case <-l.done:
			default:
				l.joined++
				f.lmu.Unlock()
				select {
				case <-l.done:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				continue
			}
			l = nil
		}
		if l != nil {
			select {
			case <-l.done:
				l = nil // answered before we asked: list anew
			default:
			}
		}
		if l == nil {
			l = &listing{gen: f.listGen, done: make(chan struct{})}
			f.list = l
			f.lmu.Unlock()
			l.resp, l.err = f.listOnce(ctx)
			close(l.done)
			if l.err != nil {
				return nil, l.err
			}
			return copyList(l.resp), nil
		}
		l.joined++
		f.lmu.Unlock()
		select {
		case <-l.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if l.err == nil {
			return copyList(l.resp), nil
		}
		// The listing we waited on failed. A failure of its caller's own
		// deadline is not ours: list again with our own; any other failure
		// is shared.
		if !errors.Is(l.err, context.Canceled) && !errors.Is(l.err, context.DeadlineExceeded) {
			return nil, l.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
}

// listChanged records that this Figaro added or removed an aria or form: no
// listing taken before it is shared after it.
func (f *Figaro) listChanged() {
	f.lmu.Lock()
	f.listGen++
	f.lmu.Unlock()
}

// listOnce sends one figaro.list on the angelus connection. A transport
// failure drops the angelus connection so the next listing redials it; the
// call and follow connections are left alone (they are separate sockets).
func (f *Figaro) listOnce(ctx context.Context) (*rpc.ListResponse, error) {
	// Bounded whatever the caller's context: every waiter hangs on this one
	// call (a census with no deadline held them all).
	ctx, cancel := f.bound(ctx)
	defer cancel()
	if f.listHook != nil {
		return f.listHook(ctx)
	}
	ang, err := f.Angelus()
	if err != nil {
		return nil, err
	}
	resp, err := AuditAng(rpc.MethodList, "", ang).ListGlobal(ctx)
	if err != nil && Unavailable(err) && ctx.Err() == nil {
		f.dropAngelus(ang)
	}
	return resp, err
}

// dropAngelus forgets the angelus connection a, if it is still the cached one.
func (f *Figaro) dropAngelus(a *sdk.Angelus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ang != nil && f.ang == a {
		_ = f.ang.Close()
		f.ang = nil
	}
}

func copyList(r *rpc.ListResponse) *rpc.ListResponse {
	if r == nil {
		return nil
	}
	c := *r
	c.Figaros = append(c.Figaros[:0:0], r.Figaros...)
	return &c
}

// ResetCalls drops the angelus and call connections after a transport
// failure, so the next call redials them. Unlike Close it keeps the follow
// connection: that is its own socket, and when it does die its watcher ends
// its follows by itself. Closing it on every listing failure ended every
// follow each time the angelus connection was dropped.
func (f *Figaro) ResetCalls() error {
	f.mu.Lock()
	calls := f.calls
	f.calls = nil
	ang := f.ang
	f.ang = nil
	f.attached = map[string]bool{}
	f.mu.Unlock()
	for _, c := range calls {
		if c != nil {
			_ = c.Close()
		}
	}
	if ang != nil {
		return ang.Close()
	}
	return nil
}
