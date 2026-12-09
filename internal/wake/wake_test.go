package wake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// The form.delta pushes a live figaro daemon sent for `figaro set` on an
// unbound form (0.85, 2026-11-25, probe): a key in a new gh subtree, a leaf
// under a new want.comments.new.<key>.
const (
	deltaTitle = `{"figaro_id":"@0000000000000000000000000000000a","schema":2,"version":3,"patch":{"object":{"Update":{"gh":{"object":{"Set":{"title":"hello"}}}},"New":{"gh":true}}},"at":1794000000001}`
	deltaNew   = `{"figaro_id":"@0000000000000000000000000000000a","schema":2,"version":4,"patch":{"object":{"Update":{"want":{"object":{"Update":{"comments":{"object":{"Update":{"new":{"object":{"Update":{"k1":{"object":{"Set":{"body":"hi"}}}},"New":{"k1":true}}}},"New":{"new":true}}}},"New":{"comments":true}}}},"New":{"want":true}}},"at":1794000000002}`
)

func TestPathsOfLiveDeltas(t *testing.T) {
	for raw, want := range map[string][]string{
		deltaTitle: {"gh.title"},
		deltaNew:   {"want.comments.new.k1.body"},
		`{"object":{"Set":{"gh":{"title":"x"}},"Delete":{"sync":1}}}`:                                        {"gh", "sync"},
		`{"object":{"Update":{"gh":{"object":{"Update":{"title":{"scalar":{"Before":"a","After":"b"}}}}}}}}`: {"gh.title"},
		`{"object":{"Update":{"sync":{"object":{"Set":{"ack":true}}}}}}`:                                     {"sync.ack"},
	} {
		got, err := Paths(json.RawMessage(raw))
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("Paths(%s) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := Paths(json.RawMessage(`[`)); err == nil {
		t.Error("an unreadable delta read as a patch")
	}
}

type fakeFollow struct {
	mu   sync.Mutex
	on   map[string]func(json.RawMessage)
	done map[string]chan struct{}
	fail map[string]bool
	hang map[string]bool // a dial that never answers until ctx ends (or its release closes)
	// release: closing it makes every dial of that hung form answer "refused"
	release map[string]chan struct{}
	cancels map[string]int // hung dials ended by their ctx
	stops   map[string]int
	n       int
	// slow: a refused dial of that form answers only after this long (a
	// loaded node: the dial is counted, its refusal not yet settled).
	slow map[string]time.Duration
}

func (f *fakeFollow) setFail(id string, v bool) { f.mu.Lock(); f.fail[id] = v; f.mu.Unlock() }
func (f *fakeFollow) tries() int                { f.mu.Lock(); defer f.mu.Unlock(); return f.n }
func (f *fakeFollow) stopped(id string) int     { f.mu.Lock(); defer f.mu.Unlock(); return f.stops[id] }

func newFakeFollow() *fakeFollow {
	return &fakeFollow{on: map[string]func(json.RawMessage){}, done: map[string]chan struct{}{}, fail: map[string]bool{}, cancels: map[string]int{}, stops: map[string]int{}}
}

func (f *fakeFollow) follow(ctx context.Context, id string, on func(json.RawMessage)) (func(), <-chan struct{}, error) {
	f.mu.Lock()
	f.n++
	if f.hang[id] {
		rel := f.release[id] // nil: never released
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			f.mu.Lock()
			f.cancels[id]++
			f.mu.Unlock()
			return nil, nil, ctx.Err()
		case <-rel:
			return nil, nil, errors.New("dial refused")
		}
	}
	if f.fail[id] {
		d := f.slow[id]
		f.mu.Unlock()
		time.Sleep(d)
		return nil, nil, errors.New("dial refused")
	}
	defer f.mu.Unlock()
	d := make(chan struct{})
	f.on[id], f.done[id] = on, d
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stops[id]++
		delete(f.on, id)
	}, d, nil
}

func (f *fakeFollow) push(id, raw string) {
	f.mu.Lock()
	on := f.on[id]
	f.mu.Unlock()
	if on != nil {
		on(json.RawMessage(raw))
	}
}

func (f *fakeFollow) drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	close(f.done[id])
	delete(f.on, id)
}

type woke struct{ critic, key string }

// rig: a watcher on the fake follow; Wake records each report.
func rig() (*Watcher, *fakeFollow, *wokeLog) {
	ff := newFakeFollow()
	got := &wokeLog{}
	w := &Watcher{Follow: ff.follow, Wake: got.add}
	return w, ff, got
}

type wokeLog struct {
	mu  sync.Mutex
	all []woke
}

func (l *wokeLog) add(c, k string) { l.mu.Lock(); l.all = append(l.all, woke{c, k}); l.mu.Unlock() }
func (l *wokeLog) n() int          { l.mu.Lock(); defer l.mu.Unlock(); return len(l.all) }

// waitFor spins (no sleep) until cond holds: follows are dialled off the caller.
// Its minute is a failure guard only, generous for a loaded node: a pass waits
// on the condition itself.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// settled waits for every dial started so far to answer and settle (Wait),
// failing the test only if that takes a minute: the pass waits on the event
// itself, never on a fixed race against the scheduler.
func settled(t *testing.T, w *Watcher) {
	t.Helper()
	done := make(chan struct{})
	go func() { w.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("dials did not settle within a minute")
	}
}

func (f *fakeFollow) has(id string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.on[id] != nil }

func cacheCritic(name string, children map[string]string) *model.Critic {
	c := &model.Critic{Name: name, Source: model.SourceGHCache}
	c.Runtime.Children = children
	return c
}

const (
	formA = "@0000000000000000000000000000000a"
	formB = "@0000000000000000000000000000000b"
)

func TestSyncFollowsOnlyGitHubCacheEntityForms(t *testing.T) {
	w, ff, _ := rig()
	defer w.Close()
	other := &model.Critic{Name: "scout", Source: model.SourceScout}
	other.Runtime.Children = map[string]string{"x": "@00000000000000000000000000000009"}
	stopped := cacheCritic("old", map[string]string{"y": "@00000000000000000000000000000008"})
	stopped.Runtime.Stopped = true
	w.Sync(context.Background(), []*model.Critic{cacheCritic("cache", map[string]string{"a": formA, "b": formB}), other, stopped})
	w.Wait() // every dial settled
	if w.Following() != 2 || ff.tries() != 2 || !ff.has(formA) || !ff.has(formB) || ff.has("@00000000000000000000000000000009") || ff.has("@00000000000000000000000000000008") {
		t.Fatalf("followed %v", ff.on)
	}
	// a retired child is dropped and its follow stopped
	w.Sync(context.Background(), []*model.Critic{cacheCritic("cache", map[string]string{"a": formA})})
	if w.Following() != 1 || ff.has(formB) {
		t.Fatalf("after retire: following %d: %v", w.Following(), ff.on)
	}
}

func TestAWriteFieldChangeIsReported(t *testing.T) {
	w, ff, got := rig()
	defer w.Close()
	w.Sync(context.Background(), []*model.Critic{cacheCritic("cache", map[string]string{"example-repo-00000001": formA})})
	waitFor(t, "the follow", func() bool { return w.Following() == 1 })
	ff.push(formA, deltaTitle)
	ff.push(formA, deltaNew)
	if got.n() != 2 || got.all[0] != (woke{"cache", "example-repo-00000001"}) {
		t.Fatalf("reported %+v, want two reports of the entity", got.all)
	}
}

func TestAReadOnlyChangeIsNotReported(t *testing.T) {
	w, ff, got := rig()
	defer w.Close()
	w.Sync(context.Background(), []*model.Critic{cacheCritic("cache", map[string]string{"k": formA})})
	waitFor(t, "the follow", func() bool { return w.Following() == 1 })
	for _, raw := range []string{
		`{"patch":{"object":{"Update":{"gh":{"object":{"Set":{"state":"MERGED"}}}}}}}`,
		`{"patch":{"object":{"Update":{"sync":{"object":{"Set":{"at":"x"}}}}}}}`,
		`{"patch":{"object":{"Update":{"want":{"object":{"Set":{"other":1}}}}}}}`,
		`{"patch":{"object":{"Set":{"track":1}}}}`,
		`not json`,
	} {
		ff.push(formA, raw)
	}
	if got.n() != 0 {
		t.Fatalf("reported read-only changes: %+v", got.all)
	}
}

// A dropped follow (daemon restart) or a refused one is followed again at the
// next listing, and the dropped connection is closed first.
func TestADroppedOrRefusedFollowIsFollowedAgain(t *testing.T) {
	w, ff, got := rig()
	defer w.Close()
	ws := []*model.Critic{cacheCritic("cache", map[string]string{"k": formA, "j": formB})}
	ff.setFail(formB, true)
	// B's refusal settles late, as on a loaded node:
	// counting B's dial is not the same as B's refusal being settled.
	ff.slow = map[string]time.Duration{formB: 100 * time.Millisecond}
	w.Sync(context.Background(), ws)
	settled(t, w) // every dial this Sync started has answered and settled
	if w.Following() != 1 || ff.tries() != 2 {
		t.Fatalf("after the first listing: following %d after %d dial(s); want 1 up, B refused", w.Following(), ff.tries())
	}
	ff.drop(formA)
	ff.setFail(formB, false)
	w.Sync(context.Background(), ws)
	settled(t, w)
	if w.Following() != 2 {
		t.Fatalf("after the second listing: following %d; want both", w.Following())
	}
	if ff.stopped(formA) != 1 {
		t.Fatalf("the dropped follow of A was stopped %d times, want 1", ff.stopped(formA))
	}
	ff.push(formA, deltaTitle)
	ff.push(formB, deltaTitle)
	if got.n() != 2 {
		t.Fatalf("re-followed forms reported %d changes, want 2", got.n())
	}
}

// Review B2: a follow that never answers blocks neither Sync nor the other
// follow, and a Sync while it is still dialling does not dial it again. The
// dials are counted after every dial either Sync started has reached the fake
// and settled (A released, then w.Wait), never after scheduler yields: #133,
// the yield-gated count read 1 dial on a loaded node (A's dial not yet at the
// fake). RED if Sync re-dials a form that is still dialling (3 dials).
func TestAStuckFollowBlocksNeitherSyncNorOthers(t *testing.T) {
	ff := newFakeFollow()
	release := make(chan struct{})
	ff.hang = map[string]bool{formA: true}
	ff.release = map[string]chan struct{}{formA: release}
	w := &Watcher{Follow: ff.follow, Wake: func(string, string) {}, Parallel: 2}
	defer w.Close()
	ws := []*model.Critic{cacheCritic("cache", map[string]string{"a": formA, "b": formB})}
	w.Sync(context.Background(), ws)
	waitFor(t, "B up beside A's stuck dial", func() bool { return ff.tries() == 2 && w.Following() == 1 && ff.has(formB) })
	w.Sync(context.Background(), ws) // returns though A is still dialling
	close(release)                   // A's dial, and any second one, now answers: refused
	w.Wait()                         // every dial either Sync started has reached the fake and settled
	if n := ff.tries(); n != 2 {
		t.Fatalf("%d dial(s), want 2 (A dialled once while stuck, B once)", n)
	}
	if w.Following() != 1 || !ff.has(formB) {
		t.Fatalf("following %d, B followed %v; want B alone", w.Following(), ff.has(formB))
	}
}

// Review B2: Close cancels a dial that never answers, returns, and leaves
// nothing followed.
func TestCloseCancelsAStuckDial(t *testing.T) {
	ff := newFakeFollow()
	ff.hang = map[string]bool{formA: true}
	w := &Watcher{Follow: ff.follow, Wake: func(string, string) {}, Parallel: 2}
	w.Sync(context.Background(), []*model.Critic{cacheCritic("cache", map[string]string{"a": formA})})
	waitFor(t, "A's dial at the fake", func() bool { return ff.tries() == 1 })
	closed := make(chan struct{})
	go func() { w.Close(); close(closed) }() // Close returns only once A's dial has ended
	select {
	case <-closed:
	case <-time.After(5 * time.Second): // a failure guard only: the pass waits on Close itself
		t.Fatal("Close did not return: A's stuck dial was not cancelled")
	}
	ff.mu.Lock()
	cancels := ff.cancels[formA]
	ff.mu.Unlock()
	if cancels != 1 || w.Following() != 0 {
		t.Fatalf("A's dial cancelled %d time(s), following %d after Close; want 1, 0", cancels, w.Following())
	}
}

func TestDialsAreBounded(t *testing.T) {
	ff := newFakeFollow()
	ff.hang = map[string]bool{}
	kids := map[string]string{}
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("@00000000000000000000000000000%03d", i)
		ff.hang[id] = true
		kids[fmt.Sprint(i)] = id
	}
	w := &Watcher{Follow: ff.follow, Wake: func(string, string) {}, Parallel: 2}
	w.Sync(context.Background(), []*model.Critic{cacheCritic("cache", kids)})
	waitFor(t, "two dials in flight", func() bool { return ff.tries() == 2 })
	for i := 0; i < 1000; i++ {
		runtime.Gosched()
	}
	if n := ff.tries(); n != 2 {
		t.Fatalf("%d dials in flight, want at most 2", n)
	}
	w.Close()
}

func TestKeysTravelInTheContext(t *testing.T) {
	if Keys(context.Background()) != nil || Keys(With(context.Background(), nil)) != nil {
		t.Fatal("an ordinary round carries wake keys")
	}
	if got := Keys(With(context.Background(), []string{"a", "b"})); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("keys %q", got)
	}
}

// The critic's own role form (the register: issue asks) is followed too; an
// issue ask there wakes the critic under the register's key.
func TestTheRegisterIsFollowedAndAnIssueAskWakes(t *testing.T) {
	w, ff, got := rig()
	defer w.Close()
	c := cacheCritic("cache", map[string]string{"k": formA})
	c.FormID = formB
	w.Sync(context.Background(), []*model.Critic{c})
	w.Wait()
	if w.Following() != 2 || !ff.has(formB) {
		t.Fatalf("following %d, register followed %v", w.Following(), ff.has(formB))
	}
	ff.push(formB, `{"patch":{"object":{"Update":{"ours":{"object":{"Update":{"praxis_new":{"object":{"Set":{"000000000001":{"summary":"x"}}}}}}}}}}}`)
	ff.push(formB, `{"patch":{"object":{"Update":{"track":{"object":{"Set":{"x":1}}}}}}}`) // ebac's index: no wake
	if got.n() != 1 || got.all[0] != (woke{"cache", model.GHCacheRegisterWake}) {
		t.Fatalf("reported %+v, want one register wake", got.all)
	}
}

// #107: a change of the cache's own read keys (gh, parsed) reports the
// entity MOVED (the critics the cache drives are woken); a seat's want or a
// sync bookkeeping change, or a register change, does not. RED if a moved
// entity is not reported, or a non-read change is.
func TestAReadKeyChangeReportsTheEntityMoved(t *testing.T) {
	w, ff, _ := rig()
	moved := &wokeLog{}
	w.Moved = moved.add
	defer w.Close()
	c := cacheCritic("cache", map[string]string{"k": formA})
	c.FormID = formB // the register
	w.Sync(context.Background(), []*model.Critic{c})
	waitFor(t, "the follows", func() bool { return w.Following() == 2 })
	for _, raw := range []string{
		`{"patch":{"object":{"Update":{"gh":{"object":{"Set":{"head":"abc"}}}}}}}`,
		`{"patch":{"object":{"Update":{"parsed":{"object":{"Set":{"links":{}}}}}}}}`,
	} {
		ff.push(formA, raw)
	}
	for _, raw := range []string{
		`{"patch":{"object":{"Update":{"sync":{"object":{"Set":{"at":"x"}}}}}}}`,
		deltaNew,
	} {
		ff.push(formA, raw)
	}
	ff.push(formB, `{"patch":{"object":{"Update":{"gh":{"object":{"Set":{"x":1}}}}}}}`)
	if moved.n() != 2 || moved.all[0] != (woke{"cache", "k"}) || moved.all[1] != (woke{"cache", "k"}) {
		t.Fatalf("moved reports %+v, want exactly the two read-key changes of k", moved.all)
	}
}

// #137 B3: a goal beat follows its seat's role form (its inputs form): an
// edit of the goal list (the beat key) wakes the beat with GoalBeatListWake;
// any other key of that form wakes nothing; a beat with no authority or no
// inputs form is not followed. RED if a list edit does not wake, or another
// key does.
func TestAGoalListEditWakesTheGoalBeat(t *testing.T) {
	w, ff, got := rig()
	defer w.Close()
	beat := &model.Critic{Name: "goal-beat-seat", Source: model.SourceGoalBeat, InputsForm: formB, Maintainer: formB}
	noAuth := &model.Critic{Name: "goal-beat-x", Source: model.SourceGoalBeat, InputsForm: "@00000000000000000000000000000007", NoAuthority: true}
	noForm := &model.Critic{Name: "goal-beat-y", Source: model.SourceGoalBeat}
	w.Sync(context.Background(), []*model.Critic{beat, noAuth, noForm})
	waitFor(t, "the follow", func() bool { return w.Following() == 1 })
	if !ff.has(formB) || ff.has("@00000000000000000000000000000007") {
		t.Fatalf("followed %v, want only the beat's inputs form", ff.on)
	}
	for _, raw := range []string{
		`{"patch":{"object":{"Update":{"reminders":{"object":{"Set":{"role":"x"}}}}}}}`,
		`{"patch":{"object":{"Set":{"mantra":"x"}}}}`,
		`{"patch":{"object":{"Update":{"gh":{"object":{"Set":{"head":"x"}}}}}}}`,
	} {
		ff.push(formB, raw)
	}
	if got.n() != 0 {
		t.Fatalf("a non-list edit woke the beat: %+v", got.all)
	}
	ff.push(formB, `{"patch":{"object":{"Update":{"beat":{"object":{"Set":{"goal_prs":"101 202"}}}}}}}`)
	ff.push(formB, `{"patch":{"object":{"Set":{"beat":{"goal_prs":"101"}}}}}`)
	if got.n() != 2 || got.all[0] != (woke{"goal-beat-seat", model.GoalBeatListWake}) || got.all[1] != (woke{"goal-beat-seat", model.GoalBeatListWake}) {
		t.Fatalf("list edits reported %+v, want two wakes of the beat", got.all)
	}
}
