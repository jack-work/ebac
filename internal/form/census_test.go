package form

import (
	"context"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// censusEndpoint is a fake figaro holding: critic c1 (claiming children k1, k2
// in its runtime.children, one written with figaro's @ prefix), its two
// claimed children, an orphan child k3 no live critic claims, a critic named
// c1-x (its name extends c1's), the ebacd heartbeat, a non-ebac form and an
// archived ebac form.
func censusEndpoint(t *testing.T) (*figarotest.Angelus, map[string]string) {
	ids := figarotest.FormIDs(8)
	id := map[string]string{"c1": ids[0], "k1": ids[1], "k2": ids[2], "k3": ids[3], "c1x": ids[4], "beat": ids[5], "notes": ids[6], "arch": ids[7]}
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{
		{ID: id["k1"], Kind: "form", Name: "ebac-c1-k1"},
		{ID: id["c1"], Kind: "form", Name: "ebac-c1"},
		{ID: id["k2"], Kind: "form", Name: "ebac-c1-k2"},
		{ID: id["k3"], Kind: "form", Name: "ebac-c1-k3"},
		{ID: id["c1x"], Kind: "form", Name: "ebac-c1-x"},
		{ID: id["beat"], Kind: "form", Name: "ebac-ebacd"},
		{ID: id["notes"], Kind: "form", Name: "notes"},
		{ID: id["arch"], Kind: "form", Name: "ebac-archived-old"},
	}
	child := `{"kind":"ebac.child","parent_critic":"c1"}`
	fa.Forms = map[string]string{
		id["c1"]:   fmt.Sprintf(`{"kind":"ebac.critic","name":"ebac-c1","critic":{"name":"c1"},"system":{"ebac":{"runtime":{"children":{"k1":"@%s","k2":%q}}}}}`, id["k1"], id["k2"]),
		id["k1"]:   child,
		id["k2"]:   child,
		id["k3"]:   child,
		id["c1x"]:  `{"kind":"ebac.critic","name":"ebac-c1-x","critic":{"name":"c1-x"}}`,
		id["beat"]: `{"kind":"ebac.daemon","beat":{"at":"2026-12-01T20:00:00Z","every_s":60}}`,
	}
	return fa, id
}

// #102: a census lists figaro ONCE and reads each ebac form at most once; a
// child a live critic claims (runtime.children, with or without figaro's @)
// is never read. RED at 0ed1b7f: every ebac-* form was read, per listing.
func TestACensusListsOnceAndNeverReadsAClaimedChild(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa, id := censusEndpoint(t)
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	critics, err := st.criticForms(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := fa.Calls(rpc.MethodList); n != 1 {
		t.Fatalf("figaro lists: %d; want 1", n)
	}
	for k, want := range map[string]int{"c1": 1, "c1x": 1, "beat": 1, "k3": 1, "k1": 0, "k2": 0, "notes": 0, "arch": 0} {
		if got := fa.Reads(id[k]); got != want {
			t.Errorf("reads of %s: %d; want %d", k, got, want)
		}
	}
	var got []string
	for _, cf := range critics {
		got = append(got, cf.ID)
	}
	if fmt.Sprint(got) != fmt.Sprint([]string{id["c1"], id["c1x"]}) {
		t.Fatalf("critics %v; want [c1 c1x] in list order", got)
	}
}

// The does-not side: a critic that claims NO children leaves its
// name-extending forms read (an unclaimed ebac-c1-k1 may be a critic of its
// own), so no form is dropped on its name alone.
func TestACensusReadsAnUnclaimedNameExtendingForm(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa, id := censusEndpoint(t)
	fa.Forms[id["c1"]] = `{"kind":"ebac.critic","name":"ebac-c1","critic":{"name":"c1"}}`
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.criticForms(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"k1", "k2", "k3", "c1x"} {
		if got := fa.Reads(id[k]); got != 1 {
			t.Errorf("reads of unclaimed %s: %d; want 1", k, got)
		}
	}
}

// review N1: a claim counts only on the form carrying the name the core gives
// that child (ebac-<critic>-<key>): a children entry naming another critic's
// form (a mistaken edit; here c1-x, whose name extends c1's) never hides it.
// RED at 00b1457: c1-x was never read.
func TestAClaimOnAnotherCriticsFormHidesNothing(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	ids := figarotest.FormIDs(3)
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{
		{ID: ids[0], Kind: "form", Name: "ebac-c1"},
		{ID: ids[1], Kind: "form", Name: "ebac-c1-k1"},
		{ID: ids[2], Kind: "form", Name: "ebac-c1-x"},
	}
	fa.Forms = map[string]string{
		ids[0]: fmt.Sprintf(`{"kind":"ebac.critic","critic":{"name":"c1"},"system":{"ebac":{"runtime":{"children":{"k1":%q,"steal":%q}}}}}`, ids[1], ids[2]),
		ids[1]: `{"kind":"ebac.child"}`,
		ids[2]: `{"kind":"ebac.critic","critic":{"name":"c1-x"}}`,
	}
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	critics, err := st.criticForms(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, cf := range critics {
		got = append(got, cf.ID)
	}
	if fmt.Sprint(got) != fmt.Sprint([]string{ids[0], ids[2]}) || fa.Reads(ids[1]) != 0 {
		t.Fatalf("critics %v, child reads %d; want [c1 c1-x] and 0", got, fa.Reads(ids[1]))
	}
}
