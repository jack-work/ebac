package fleet

import (
	"context"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
	"github.com/jack-work/ebac/internal/form"
)

// #102 acceptance: one roster (ebac ls --live, and ebacd's own) lists figaro
// ONCE and reads each critic form and the heartbeat form ONCE; a critic's
// claimed child forms, a role form figaro listed and the snapshots cost no
// read; a seat aria figaro listed costs no attach. RED at 0ed1b7f: two lists
// for the critics plus a third for the heartbeat (which read every form),
// and a second read of each critic form for its snapshot, one more for its
// seat, and an attach per seat.
func TestARosterListsOnceAndReadsEachFormOnce(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	ids := figarotest.FormIDs(7)
	id := map[string]string{"c1": ids[0], "k1": ids[1], "c2": ids[2], "role": ids[3], "beat": ids[4], "notes": ids[5], "c3": ids[6]}
	aria1, aria2 := fmt.Sprintf("%032x", 0xa1), fmt.Sprintf("%032x", 0xa2)
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{
		{ID: id["c1"], Kind: "form", Name: "ebac-c1"},
		{ID: id["k1"], Kind: "form", Name: "ebac-c1-k1"},
		{ID: id["c2"], Kind: "form", Name: "ebac-c2"},
		{ID: id["c3"], Kind: "form", Name: "ebac-c3"},
		{ID: id["role"], Kind: "form", Name: "alerts", TargetAria: aria2},
		{ID: id["beat"], Kind: "form", Name: "ebac-ebacd"},
		{ID: id["notes"], Kind: "form", Name: "notes"},
		{ID: aria1, Kind: "conversation"},
		{ID: aria2, Kind: "conversation"},
	}
	fa.Forms = map[string]string{
		id["c1"]: fmt.Sprintf(`{"kind":"ebac.critic","name":"ebac-c1","target-aria":%q,"critic":{"name":"c1"},"system":{"ebac":{"runtime":{"children":{"k1":%q}}}}}`, aria1, id["k1"]),
		id["k1"]:   `{"kind":"ebac.child"}`,
		id["c2"]:   fmt.Sprintf(`{"kind":"ebac.critic","name":"ebac-c2","critic":{"name":"c2","keel":{"alert_role":%q}}}`, id["role"]),
		id["c3"]:   `{"kind":"ebac.critic","name":"ebac-c3","critic":{}}`,
		id["beat"]: `{"kind":"ebac.daemon","beat":{"at":"2026-12-01T20:00:00Z","every_s":60}}`,
	}
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	rows, sum, err := BuildRoster(context.Background(), st, f, "")
	if err != nil {
		t.Fatal(err)
	}
	if n := fa.Calls(rpc.MethodList); n != 1 {
		t.Errorf("figaro lists: %d; want 1", n)
	}
	for k, want := range map[string]int{"c1": 1, "c2": 1, "c3": 1, "beat": 1, "k1": 0, "role": 0, "notes": 0} {
		if got := fa.Reads(id[k]); got != want {
			t.Errorf("reads of %s: %d; want %d", k, got, want)
		}
	}
	// Seat arias only: a form read attaches its form id once (#100's call pool).
	if n := fa.Attaches(aria1) + fa.Attaches(aria2); n != 0 {
		t.Errorf("seat attaches: %d; want 0 (both seats are listed arias)", n)
	}
	seats := map[string]string{}
	for _, r := range rows {
		seats[r.Critic] = r.Seat
	}
	want := map[string]string{"c1": aria1, "c2": aria2, "c3": ""}
	if fmt.Sprint(seats) != fmt.Sprint(want) {
		t.Fatalf("seats %v; want %v (c3 is the broken critic: its seat is its form's holder, none)", seats, want)
	}
	if sum.Critics != 3 || sum.Unhealthy < 1 {
		t.Fatalf("summary %+v; want 3 critics, the broken one unhealthy", sum)
	}
}

// The does-not side of the seat rule: a seat aria figaro did NOT list is
// asked (one attach), never scored from the list's silence.
func TestARosterAttachesASeatFigaroDidNotList(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	ids := figarotest.FormIDs(1)
	gone := fmt.Sprintf("%032x", 0xdead)
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{{ID: ids[0], Kind: "form", Name: "ebac-c1"}}
	fa.Forms = map[string]string{ids[0]: fmt.Sprintf(`{"kind":"ebac.critic","target-aria":%q,"critic":{"name":"c1"}}`, gone)}
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := BuildRoster(context.Background(), st, f, ""); err != nil {
		t.Fatal(err)
	}
	if n := fa.Attaches(gone); n != 1 {
		t.Fatalf("attaches of the unlisted seat: %d; want 1", n)
	}
}
