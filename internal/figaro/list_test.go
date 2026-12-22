package figaro

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// waitJoined returns once a listing started after gen store changes is in flight with n callers waiting on it. The
// tests wait for their callers, not for a time in which a loaded node may not have run them yet.
func waitJoined(t *testing.T, f *Figaro, gen uint64, n int) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
		f.lmu.Lock()
		ok := f.list != nil && f.list.gen == gen && f.list.joined == n
		f.lmu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no listing of generation %d with %d callers waiting within a minute", gen, n)
		}
	}
}

// The follow loop of 12-09 (figaro 0.103.2): ebacd listed the store from
// three places at once (the critic listing, the census, lease renewals), all
// on the one angelus connection. Three answers of ~6.5 MB queued together
// passed the daemon's 16 MiB per-connection outbox, the daemon dropped the
// connection every minute, and the guard's reset then ended every follow.
// Listings that overlap must share ONE figaro.list.
func TestOverlappingListingsShareOneList(t *testing.T) {
	fa := figarotest.New(t)
	ids := figarotest.FormIDs(3)
	for _, id := range ids {
		fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: "@" + id, Kind: "form", Name: "ebac-x"})
	}
	fa.ListGate = make(chan struct{})
	f := NewFigaro(fa.Sock)
	defer f.Close()

	var wg sync.WaitGroup
	errs := make([]error, 3)
	wg.Add(3)
	go func() { defer wg.Done(); _, errs[0] = f.ListArias(context.Background()) }()
	go func() { defer wg.Done(); _, errs[1] = f.FormsNamed(context.Background(), "ebac-x") }()
	go func() { defer wg.Done(); errs[2] = f.RenewLeases(context.Background(), []string{"@nobody"}, time.Hour) }()
	waitJoined(t, f, 0, 2)
	close(fa.ListGate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("listing %d: %v", i, err)
		}
	}
	if n := fa.Calls(rpc.MethodList); n != 1 {
		t.Fatalf("three overlapping listings sent %d figaro.list; want 1 shared", n)
	}
}

// A shared answer is each caller's own copy, and a listing that has already
// answered is never handed to a later caller: that caller lists anew.
func TestListGlobalCopiesAndListsAgainOnceAnswered(t *testing.T) {
	gate := make(chan struct{})
	var mu sync.Mutex
	lists := 0
	f := &Figaro{listHook: func(context.Context) (*rpc.ListResponse, error) {
		mu.Lock()
		lists++
		mu.Unlock()
		<-gate
		return &rpc.ListResponse{Figaros: []rpc.FigaroInfoResponse{{ID: "@a"}, {ID: "@b"}}}, nil
	}}
	got := make([]*rpc.ListResponse, 2)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i], _ = f.ListGlobal(context.Background()) }(i)
	}
	waitJoined(t, f, 0, 1)
	close(gate)
	wg.Wait()
	if lists != 1 {
		t.Fatalf("two overlapping listings sent %d lists; want 1", lists)
	}
	got[0].Figaros[0].ID = "@edited"
	if got[1].Figaros[0].ID != "@a" {
		t.Fatalf("a caller's edit reached another caller's answer: %q", got[1].Figaros[0].ID)
	}
	if _, err := f.ListGlobal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if lists != 2 {
		t.Fatalf("a listing after the shared one answered sent %d lists in all; want 2", lists)
	}
}

// A waiter is not failed by the listing it waited on running out of its
// caller's own deadline: it lists again with its own. Any other failure of
// the shared listing is the waiter's too.
func TestListGlobalWaiterOutlivesTheLeadersDeadline(t *testing.T) {
	gate := make(chan struct{})
	var mu sync.Mutex
	lists := 0
	f := &Figaro{listHook: func(ctx context.Context) (*rpc.ListResponse, error) {
		mu.Lock()
		lists++
		n := lists
		mu.Unlock()
		if n == 1 {
			<-ctx.Done() // the leader's deadline ends its listing
			return nil, ctx.Err()
		}
		<-gate
		return &rpc.ListResponse{Figaros: []rpc.FigaroInfoResponse{{ID: "@a"}}}, nil
	}}
	lctx, cancel := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() { _, err := f.ListGlobal(lctx); leader <- err }()
	waitJoined(t, f, 0, 0)
	waiter := make(chan error, 1)
	go func() { _, err := f.ListGlobal(context.Background()); waiter <- err }()
	waitJoined(t, f, 0, 1)
	cancel()
	if err := <-leader; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader: %v; want its own context's end", err)
	}
	close(gate)
	if err := <-waiter; err != nil {
		t.Fatalf("waiter failed with the leader's deadline: %v", err)
	}

	boom := errors.New("daemon says no")
	f2 := &Figaro{listHook: func(context.Context) (*rpc.ListResponse, error) {
		time.Sleep(50 * time.Millisecond)
		return nil, boom
	}}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); _, errs[i] = f2.ListGlobal(context.Background()) }(i)
	}
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, boom) {
			t.Fatalf("caller %d: %v; want the shared failure", i, err)
		}
	}
}

// The guard's reset after a failed listing drops the angelus and call
// connections but NOT the follow connection: follows keep receiving. Closing
// it ended every follow each time the angelus connection was dropped (the
// per-minute 'dropped: following again' loop of 12-09).
func TestResetCallsKeepsFollows(t *testing.T) {
	fa := figarotest.New(t)
	f := NewFigaro(fa.Sock)
	defer f.Close()
	id := figarotest.FormIDs(1)[0]
	got := make(chan string, 4)
	stop, done, err := f.FollowForm(context.Background(), id, func(p json.RawMessage) {
		var d struct {
			AriaID string `json:"aria_id"`
		}
		_ = json.Unmarshal(p, &d)
		got <- d.AriaID
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := f.ListArias(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.ResetCalls(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		t.Fatal("resetting the call connections ended a follow")
	case <-time.After(200 * time.Millisecond):
	}
	fa.Push(id, "pr.1")
	select {
	case s := <-got:
		if s != id {
			t.Fatalf("push reached %q; want %q", s, id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a follow stopped receiving after the call connections were reset")
	}
	// The angelus connection redials on the next listing.
	if _, err := f.ListArias(context.Background()); err != nil {
		t.Fatalf("listing after the reset: %v", err)
	}
}

// A form or aria this Figaro mints or kills ends the sharing: a caller after
// it does not take a listing started before it (mint-if-none-found,
// read-after-mint), yet it waits for that listing to end before its own:
// never two figaro.list in flight at once (the bound is the point).
func TestAListingAfterAMintOrKillIsFreshAndStillOneInFlight(t *testing.T) {
	gate, gate2 := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	lists, inflight, peak := 0, 0, 0
	f := &Figaro{listHook: func(context.Context) (*rpc.ListResponse, error) {
		mu.Lock()
		lists++
		n := lists
		inflight++
		if inflight > peak {
			peak = inflight
		}
		mu.Unlock()
		if n == 1 {
			<-gate
		} else {
			<-gate2 // the fresh listing stays in flight until both callers are on it
		}
		mu.Lock()
		inflight--
		mu.Unlock()
		return &rpc.ListResponse{Figaros: []rpc.FigaroInfoResponse{{ID: "@listing", Name: string(rune('0' + n))}}}, nil
	}}
	var wg sync.WaitGroup
	got := make([]*rpc.ListResponse, 3)
	wg.Add(1)
	go func() { defer wg.Done(); got[0], _ = f.ListGlobal(context.Background()) }()
	waitJoined(t, f, 0, 0)
	f.listChanged()
	f.listChanged() // two mints inside one listing
	for i := 1; i <= 2; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i], _ = f.ListGlobal(context.Background()) }(i)
	}
	waitJoined(t, f, 0, 2)
	close(gate)
	waitJoined(t, f, 2, 1)
	close(gate2)
	wg.Wait()
	if peak != 1 {
		t.Fatalf("%d figaro.list in flight at once across the mints; want 1", peak)
	}
	if lists != 2 {
		t.Fatalf("%d lists; want 2 (the one before the mints, one fresh shared by both callers after)", lists)
	}
	for i := 1; i <= 2; i++ {
		if got[i] == nil || got[i].Figaros[0].Name != "2" {
			t.Fatalf("caller %d after the mints got %+v; want the fresh listing", i, got[i])
		}
	}
}
