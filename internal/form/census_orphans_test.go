package form

import (
	"context"
	"fmt"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/gluck/ebac/internal/figaro"
	"github.com/gluck/ebac/internal/figaro/figarotest"
)

// orphanDoor is a fake figaro holding critic c1 (its runtime.children lists
// NOTHING: its state write was refused, work-branches 12-04), `names` distinct
// child names under it with `twins` forms each (kind ebac.child, parent c1),
// and a critic c2 whose form has a stale twin (two forms claim c2).
func orphanDoor(t *testing.T, names, twins int) (*figarotest.Angelus, map[string]string, []string) {
	ids := figarotest.FormIDs(3 + names*twins)
	id := map[string]string{"c1": ids[0], "c2": ids[1], "c2b": ids[2]}
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{
		{ID: id["c1"], Kind: "form", Name: "ebac-c1"},
		{ID: id["c2"], Kind: "form", Name: "ebac-c2"},
		{ID: id["c2b"], Kind: "form", Name: "ebac-c2"},
	}
	fa.Forms = map[string]string{
		id["c1"]:  `{"kind":"ebac.critic","name":"ebac-c1","critic":{"name":"c1"}}`,
		id["c2"]:  `{"kind":"ebac.critic","name":"ebac-c2","critic":{"name":"c2"}}`,
		id["c2b"]: `{"kind":"ebac.critic","name":"ebac-c2","critic":{"name":"c2"}}`,
	}
	var orphans []string
	for n := 0; n < names; n++ {
		for k := 0; k < twins; k++ {
			oid := ids[3+n*twins+k]
			fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: oid, Kind: "form", Name: fmt.Sprintf("ebac-c1-branch--%d", n)})
			fa.Forms[oid] = `{"kind":"ebac.child","parent_critic":"c1"}`
			orphans = append(orphans, oid)
		}
	}
	return fa, id, orphans
}

func orphanReads(fa *figarotest.Angelus, orphans []string) int {
	n := 0
	for _, o := range orphans {
		n += fa.Reads(o)
	}
	return n
}

// #156b: a critic that cannot record its children re-mints them under the
// same names every round (work-branches: ~9.6k forms over ~93 names, 12-04), and
// every census read each one (64 s). The census now reads ONE form per name
// and, when it is that critic's child, none of its twins. RED at e0170d0:
// 1000 orphan reads.
func TestACensusReadsOneOrphanPerName(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa, id, orphans := orphanDoor(t, 10, 100)
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.criticForms(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := orphanReads(fa, orphans); got != 10 {
		t.Fatalf("orphan reads: %d; want 10 (one per name, of 1000 forms)", got)
	}
	// The does-not side: twin CRITIC forms (a stale duplicate) are both read,
	// so ebac ls still reports the duplicate.
	if fa.Reads(id["c2"]) != 1 || fa.Reads(id["c2b"]) != 1 {
		t.Fatalf("reads of the twin critic forms: %d, %d; want 1, 1", fa.Reads(id["c2"]), fa.Reads(id["c2b"]))
	}
}

// The does-not side: twins whose first form names a parent that is NOT a read
// critic (here ebac-gone is a plain form, not a critic) are all read, so
// nothing is hidden on its name alone.
func TestACensusReadsTwinsOfAnUnprovenName(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	ids := figarotest.FormIDs(11)
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{{ID: ids[0], Kind: "form", Name: "ebac-gone"}}
	fa.Forms = map[string]string{ids[0]: `{"kind":"notes","name":"ebac-gone"}`}
	var twins []string
	for k := 1; k <= 10; k++ {
		fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: ids[k], Kind: "form", Name: fmt.Sprintf("ebac-gone-branch--%d", k%2)})
		fa.Forms[ids[k]] = `{"kind":"ebac.child","parent_critic":"gone"}`
		twins = append(twins, ids[k])
	}
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.criticForms(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := orphanReads(fa, twins); got != 10 {
		t.Fatalf("reads of unproven twins: %d; want all 10", got)
	}
}
