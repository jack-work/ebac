package fleet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
	"github.com/jack-work/ebac/internal/form"
)

// queueEndpoint is the #156 incident, production-shaped (synthetic names): figaro
// holds the queue form ebac-queue with its items in the given states, a stray
// form that took the name ebac-queue but is not a queue, nCritics critic
// forms, each with a child it claims, and a non-ebac form. On 12-04 the live
// figaro held ~10,700 forms, ~9,900 of them ebac-*; ebac queue promote read
// every one of them three times every 10 minutes to find a queue whose items
// were all done.
func queueEndpoint(t *testing.T, nCritics int, states ...string) (*figarotest.Angelus, string, string, []string) {
	t.Helper()
	ids := figarotest.FormIDs(3 + 2*nCritics)
	at := func(i int) string { return "@" + ids[i] }
	queue, stray, notes := at(0), at(1), at(2)
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{
		{ID: stray, Kind: "form", Name: "ebac-queue"},
		{ID: notes, Kind: "form", Name: "notes"},
		{ID: queue, Kind: "form", Name: "ebac-queue"},
	}
	var items []string
	for i, s := range states {
		items = append(items, fmt.Sprintf(`"q_o_r_%d":{"id":"o_r_%d","owner":"o","repo":"r","number":%d,"priority":0,"seq":%d,"state":%q}`, i, i, i, i, s))
	}
	fa.Forms = map[string]string{
		queue: `{"kind":"ebac.queue","name":"ebac-queue","config":{"max_active":0}` + func() string {
			if len(items) == 0 {
				return ""
			}
			return "," + strings.Join(items, ",")
		}() + `}`,
		stray: `{"kind":"notes","name":"ebac-queue"}`,
		notes: `{"kind":"notes","name":"notes"}`,
	}
	var others []string
	for c := 0; c < nCritics; c++ {
		critic, child := at(3+2*c), at(4+2*c)
		fa.Rows = append(fa.Rows,
			rpc.FigaroInfoResponse{ID: critic, Kind: "form", Name: fmt.Sprintf("ebac-c%d", c)},
			rpc.FigaroInfoResponse{ID: child, Kind: "form", Name: fmt.Sprintf("ebac-c%d-k", c)})
		fa.Forms[critic] = fmt.Sprintf(`{"kind":"ebac.critic","name":"ebac-c%d","critic":{"name":"c%d"},"system":{"ebac":{"runtime":{"children":{"k":%q}}}}}`, c, c, child)
		fa.Forms[child] = `{"kind":"ebac.child"}`
		others = append(others, critic, child)
	}
	others = append(others, notes)
	return fa, queue, stray, others
}

func promoteWith(t *testing.T, fa *figarotest.Angelus, readCap int) (*PromoteResult, string, error) {
	t.Helper()
	t.Setenv("EBAC_STATE", t.TempDir())
	f := figaro.NewFigaro(fa.Sock)
	t.Cleanup(func() { _ = f.Close() })
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	st.CensusReadCap = readCap
	found, err := FindForms(context.Background(), f, QueueFormName, "ebac.queue")
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 {
		t.Fatalf("queues found: %v; want one", found)
	}
	var out bytes.Buffer
	p := &Promoter{Store: st, Fig: f, FormID: found[0], Out: &out}
	res, err := p.Promote(context.Background())
	return res, out.String(), err
}

// #156: finding the queue reads only the forms NAMED ebac-queue (the queue,
// and a stray that took the name, refused on its kind), never any other form.
// RED at 41e2cadb: QueueForm read every form in figaro.
func TestFindingTheQueueReadsOnlyFormsNamedForIt(t *testing.T) {
	fa, queue, stray, others := queueEndpoint(t, 20, "done")
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	got, err := QueueForm(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if got != queue {
		t.Fatalf("queue %s; want %s", got, queue)
	}
	if n := fa.Calls(rpc.MethodList); n != 1 {
		t.Errorf("figaro lists: %d; want 1", n)
	}
	for id, want := range map[string]int{queue: 1, stray: 1} {
		if n := fa.Reads(id); n != want {
			t.Errorf("reads of %s: %d; want %d", id, n, want)
		}
	}
	read := 0
	for _, id := range others {
		read += fa.Reads(id)
	}
	if read != 0 {
		t.Fatalf("read %d of the %d forms not named ebac-queue; want 0", read, len(others))
	}
}

// More forms named for a singleton than FindFormsMaxNamed: refused, none read.
func TestFindFormsRefusesPastTheNamedCapWithoutReading(t *testing.T) {
	fa := figarotest.New(t)
	ids := figarotest.FormIDs(FindFormsMaxNamed + 1)
	for _, id := range ids {
		fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: "@" + id, Kind: "form", Name: "ebac-queue"})
	}
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	_, err := FindForms(context.Background(), f, QueueFormName, "ebac.queue")
	want := "find ebac.queue: 9 forms named ebac-queue, over the cap of 8: none read; remove the strays"
	if err == nil || err.Error() != want {
		t.Fatalf("err %v; want %q", err, want)
	}
	for _, id := range ids {
		if n := fa.Reads("@" + id); n != 0 {
			t.Fatalf("read %s %d time(s) past the cap", id, n)
		}
	}
	// Control: at the cap, every named form is read.
	fa.Rows = fa.Rows[:FindFormsMaxNamed]
	if _, err := FindForms(context.Background(), f, QueueFormName, "ebac.queue"); err != nil {
		t.Fatalf("at the cap: %v", err)
	}
	if n := fa.Reads("@" + ids[0]); n != 1 {
		t.Fatalf("at the cap, reads of the first: %d; want 1", n)
	}
}

// #156 incident replay: an idle queue (every item done) is promoted with no
// critic census: no critic, child or other form is read, and figaro is listed
// twice (find the queue, renew its lease). RED at 41e2cadb: every form read.
func TestAnIdleQueueIsPromotedWithoutACensus(t *testing.T) {
	fa, queue, _, others := queueEndpoint(t, 20, "done", "done", "dropped", "claimed")
	res, out, err := promoteWith(t, fa, 0)
	if err != nil {
		t.Fatal(err)
	}
	if out != "queue: idle: 4 item(s), none pending or promoted: critic census skipped\n" {
		t.Fatalf("out %q", out)
	}
	if res.Active != 0 || res.Pending != 0 || len(res.Promoted) != 0 {
		t.Fatalf("res %+v", res)
	}
	read := 0
	for _, id := range others {
		read += fa.Reads(id)
	}
	if read != 0 {
		t.Fatalf("read %d of the %d other forms; want 0", read, len(others))
	}
	if n := fa.Reads(queue); n != 2 {
		t.Errorf("reads of the queue: %d; want 2 (find, then read its items)", n)
	}
	if n := fa.Calls(rpc.MethodList); n != 2 {
		t.Errorf("figaro lists: %d; want 2", n)
	}
}

// The other arm: a pending item needs the critics (coverage, capacity), so
// the census runs and reads each critic once, never a claimed child.
func TestAPendingItemTakesTheCensus(t *testing.T) {
	fa, _, _, _ := queueEndpoint(t, 3, "pending")
	// The census reads 5 forms (the queue, the stray, 3 critics): a cap of
	// exactly 5 admits it.
	res, out, err := promoteWith(t, fa, 5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "at capacity: 3/0 active" {
		t.Fatalf("skipped %q (out %q); want at capacity: 3/0 active", res.Skipped, out)
	}
	ids := figarotest.FormIDs(9)
	for c := 0; c < 3; c++ {
		if n := fa.Reads("@" + ids[3+2*c]); n != 1 {
			t.Errorf("reads of critic c%d: %d; want 1", c, n)
		}
		if n := fa.Reads("@" + ids[4+2*c]); n != 0 {
			t.Errorf("reads of claimed child of c%d: %d; want 0", c, n)
		}
	}
}

// A census over Store.CensusReadCap refuses before it reads the batch that
// would cross the cap: promote fails (the unit's alarm) having read none.
func TestACensusOverItsReadCapRefusesUnread(t *testing.T) {
	fa, _, _, others := queueEndpoint(t, 3, "pending")
	_, _, err := promoteWith(t, fa, 4) // one under the 5 it would read

	if !errors.Is(err, form.ErrCensusOverCap) {
		t.Fatalf("err %v; want ErrCensusOverCap", err)
	}
	read := 0
	for _, id := range others {
		read += fa.Reads(id)
	}
	if read != 0 {
		t.Fatalf("read %d form(s) past the cap; want 0", read)
	}
}

// needsCritics, state by state: only pending and promoted items need them.
func TestNeedsCriticsByState(t *testing.T) {
	for _, tc := range []struct {
		states []QueueState
		want   bool
	}{
		{nil, false},
		{[]QueueState{QDone}, false},
		{[]QueueState{QDropped}, false},
		{[]QueueState{QClaimed}, false},
		{[]QueueState{QPending}, true},
		{[]QueueState{QPromoted}, true},
		{[]QueueState{QDone, QDropped, QClaimed, QPending}, true},
	} {
		var items []QueueItem
		for _, s := range tc.states {
			items = append(items, QueueItem{State: s})
		}
		if got := needsCritics(items); got != tc.want {
			t.Errorf("needsCritics(%v) = %v; want %v", tc.states, got, tc.want)
		}
	}
}
