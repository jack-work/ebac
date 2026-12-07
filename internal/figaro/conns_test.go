package figaro

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// The saturating shape (#100, 12-01): a CLI reading every candidate form (ebac ls
// read 380-670, one connection each) and ebacd keeping its pool. Connections
// stay fixed whatever the number of forms; each form is attached once.
func TestConnectionsStayFixedWhateverTheNumberOfFormsRead(t *testing.T) {
	for _, c := range []struct {
		name      string
		callConns int
		forms     int
		want      int // the angelus connection + the call pool
	}{
		{"a CLI reading 60 forms twice dials two", 1, 60, 2},
		{"ebacd reading 60 forms twice with a pool of two dials three", 2, 60, 3},
		{"one form read twice dials two", 1, 1, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			fa := figarotest.New(t)
			f := NewFigaro(fa.Sock)
			f.CallConns = c.callConns
			defer f.Close()
			ids := figarotest.FormIDs(c.forms)
			for pass := 0; pass < 2; pass++ {
				for _, id := range ids {
					m, v, err := f.FormRaw(context.Background(), id)
					if err != nil {
						t.Fatalf("read %s: %v", id, err)
					}
					if string(m["name"]) != fmt.Sprintf("%q", id) || v != 7 {
						t.Fatalf("read %s answered %s at %d; want its own name at 7", id, m["name"], v)
					}
				}
			}
			if got := fa.Dialled(); got != c.want {
				t.Fatalf("%d forms read twice dialled %d connections; want %d", c.forms, got, c.want)
			}
			for _, id := range ids {
				if n := fa.Attaches(id); n != 1 {
					t.Fatalf("form %s attached %d times over two reads; want 1", id, n)
				}
			}
		})
	}
}

// Concurrent first calls share one dial: a listing reads 8 forms at once and
// no call opens a connection only to drop it (the build sandbox saw a show
// run dial 3). The hook holds a dial until a second one starts or 500 ms pass.
func TestConcurrentFirstCallsShareOneDial(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	var mu sync.Mutex
	inside := 0
	second := make(chan struct{})
	var once sync.Once
	f.dialing = func() {
		mu.Lock()
		inside++
		if inside == 2 {
			once.Do(func() { close(second) })
		}
		mu.Unlock()
		select {
		case <-second:
		case <-time.After(500 * time.Millisecond):
		}
	}
	ids := figarotest.FormIDs(8)
	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			_, _, errs[i] = f.FormRaw(context.Background(), id)
		}(i, id)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("read %s: %v", ids[i], err)
		}
	}
	if n := fa.Dialled(); n != 2 {
		t.Fatalf("8 concurrent first reads dialled %d connections; want 2 (angelus + one call connection)", n)
	}
}

func follower(t *testing.T, f *Figaro, id string, got chan string) (func(), <-chan struct{}) {
	t.Helper()
	stop, done, err := f.FollowForm(context.Background(), id, func(p json.RawMessage) {
		var d struct {
			AriaID string `json:"aria_id"`
		}
		_ = json.Unmarshal(p, &d)
		got <- id + "<-" + d.AriaID
	})
	if err != nil {
		t.Fatalf("follow %s: %v", id, err)
	}
	return stop, done
}

// Every follow shares one connection, and each form's pushes reach only the
// follow of that form.
func TestFollowsShareOneConnectionAndPushesReachOnlyTheirForm(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	ids := figarotest.FormIDs(41)
	got := make(chan string, 100)
	stops := map[string]func(){}
	dones := map[string]<-chan struct{}{}
	for _, id := range ids[:40] {
		stops[id], dones[id] = follower(t, f, id, got)
	}
	if n := fa.Dialled(); n != 1 {
		t.Fatalf("40 follows dialled %d connections; want 1", n)
	}

	fa.Push(ids[3], "pr.1")
	if s := recv(t, got); s != ids[3]+"<-"+ids[3] {
		t.Fatalf("push on %s reached %s; want only its own follow", ids[3], s)
	}
	// Rejecting arm: a push naming a form nobody follows, on the connection
	// that carries the follows, reaches no handler.
	fa.PushStray(ids[40], "pr.1")
	fa.Push(ids[5], "pr.2")
	if s := recv(t, got); s != ids[5]+"<-"+ids[5] {
		t.Fatalf("after an unfollowed push, next delivery %s; want %s<-%s", s, ids[5], ids[5])
	}

	// stop unfollows that form only: its done closes, the daemon is told, the
	// others still hear.
	stops[ids[3]]()
	waitDone(t, dones[ids[3]], "stop did not close its follow's done")
	if unf := fa.Unfollows(); len(unf) != 1 || unf[0] != ids[3] {
		t.Fatalf("daemon saw unfollows %v; want exactly [%s]", unf, ids[3])
	}
	fa.Push(ids[3], "pr.3")
	fa.Push(ids[7], "pr.3")
	if s := recv(t, got); s != ids[7]+"<-"+ids[7] {
		t.Fatalf("after stop, delivery %s; want %s<-%s (the stopped form silent)", s, ids[7], ids[7])
	}
	select {
	case <-dones[ids[7]]:
		t.Fatal("stopping one follow ended another")
	default:
	}
}

// figaro closing a form ends that form's follow only.
func TestAClosedFormEndsItsFollowOnly(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	ids := figarotest.FormIDs(2)
	got := make(chan string, 10)
	_, doneA := follower(t, f, ids[0], got)
	_, doneB := follower(t, f, ids[1], got)
	fa.Closed(ids[0])
	waitDone(t, doneA, "a closed form's follow still up")
	fa.Push(ids[1], "pr.1")
	if s := recv(t, got); s != ids[1]+"<-"+ids[1] {
		t.Fatalf("after closing %s, delivery %s; want %s<-%s", ids[0], s, ids[1], ids[1])
	}
	select {
	case <-doneB:
		t.Fatal("closing one form ended the other's follow")
	default:
	}
}

// A daemon restart drops the shared follow connection: every follow ends
// (done closes) and the next follow dials a fresh connection.
func TestADroppedFollowConnectionEndsEveryFollowAndTheNextRedials(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	ids := figarotest.FormIDs(3)
	got := make(chan string, 10)
	var dones []<-chan struct{}
	for _, id := range ids {
		_, done := follower(t, f, id, got)
		dones = append(dones, done)
	}
	fa.DropAll()
	for i, d := range dones {
		waitDone(t, d, fmt.Sprintf("follow %d still up after its connection dropped", i))
	}
	follower(t, f, ids[0], got)
	if n := fa.Dialled(); n != 2 {
		t.Fatalf("dials after one drop and a re-follow: %d; want 2", n)
	}
	fa.Push(ids[0], "pr.1")
	if s := recv(t, got); s != ids[0]+"<-"+ids[0] {
		t.Fatalf("re-follow got %q", s)
	}
}

// A call connection that dies is redialled on the next call, not used dead.
func TestADeadCallConnectionIsRedialledOnTheNextCall(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	id := figarotest.FormIDs(1)[0]
	if _, _, err := f.FormRaw(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	fa.DropAll()
	// The first call after a drop may fail on the dead connection ...
	_, _, _ = f.FormRaw(context.Background(), id)
	// ... and the next one succeeds over a fresh one.
	if _, _, err := f.FormRaw(context.Background(), id); err != nil {
		t.Fatalf("read after the drop and one failed call: %v", err)
	}
}

// The daemon answering with an error is not a dead connection, whatever the
// answer's text: the next call reuses it (review B2: a peer forward that timed
// out answers "context deadline exceeded").
func TestAnAnsweredErrorKeepsTheCallConnection(t *testing.T) {
	for _, msg := range []string{
		"figaro.form: refused",
		"resolve @x on peer: context deadline exceeded",
		"forward: dial peer: connection refused",
		"forward: connection closed",
	} {
		t.Run(msg, func(t *testing.T) {
			fa := figarotest.New(t)
			ids := figarotest.FormIDs(2)
			fa.Refuse = map[string]string{ids[0]: msg}
			f := NewFigaro(fa.Sock)
			defer f.Close()
			if _, _, err := f.FormRaw(context.Background(), ids[0]); err == nil {
				t.Fatalf("read of refused %s: no error", ids[0])
			}
			if _, _, err := f.FormRaw(context.Background(), ids[1]); err != nil {
				t.Fatalf("read %s after the answer %q: %v", ids[1], msg, err)
			}
			if n := fa.Dialled(); n != 2 {
				t.Fatalf("dials after the answer %q and one read: %d; want 2 (angelus + the one call connection)", msg, n)
			}
		})
	}
}

// The caller's own deadline is not a dead connection: the call it gave up
// on finishes at the daemon, and the next call reuses the connection.
func TestTheCallersDeadlineKeepsTheCallConnection(t *testing.T) {
	fa := figarotest.New(t)
	ids := figarotest.FormIDs(2)
	release := make(chan struct{})
	fa.OnForm = func(id string) {
		if id == ids[0] {
			<-release
		}
	}
	f := NewFigaro(fa.Sock)
	f.Timeout = 200 * time.Millisecond
	defer f.Close()
	if _, _, err := f.FormRaw(context.Background(), ids[0]); err == nil {
		t.Fatalf("read of held %s: no error past the caller's deadline", ids[0])
	}
	close(release)
	if _, _, err := f.FormRaw(context.Background(), ids[1]); err != nil {
		t.Fatalf("read %s after a deadline: %v", ids[1], err)
	}
	if n := fa.Dialled(); n != 2 {
		t.Fatalf("dials after a caller's deadline and one read: %d; want 2", n)
	}
}

// A follow connection that dies ends its own follows even when a FollowForm
// has already dialled its successor before the death was handled (review B1).
func TestADeadFollowConnectionEndsItsFollowsAfterASuccessorIsDialled(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	ids := figarotest.FormIDs(2)
	seen, gate := make(chan struct{}), make(chan struct{})
	var first sync.Once
	f.followDied = func() { first.Do(func() { close(seen); <-gate }) }
	got := make(chan string, 10)
	_, doneA := follower(t, f, ids[0], got)
	fa.DropAll()
	select {
	case <-seen: // the first connection is dead; its follows not yet ended
	case <-time.After(5 * time.Second):
		t.Fatal("the dropped follow connection was never seen dead")
	}
	_, doneB := follower(t, f, ids[1], got) // dials the successor first
	close(gate)
	waitDone(t, doneA, "the dead connection's follow never ended once a successor was up")
	fa.Push(ids[1], "pr.1")
	if s := recv(t, got); s != ids[1]+"<-"+ids[1] {
		t.Fatalf("the successor's follow got %q", s)
	}
	select {
	case <-doneB:
		t.Fatal("the successor's follow ended with the dead connection")
	default:
	}
}

func waitDone(t *testing.T, d <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-d:
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
	}
}

func recv(t *testing.T, ch chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery within 5 s")
		return ""
	}
}
