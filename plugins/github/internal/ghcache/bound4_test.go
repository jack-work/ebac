package ghcache

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// resolvedWorld: one PR of ours, 30 conversation comments and 20 review threads of 3, every comment ours, every
// thread resolved; agreed over two rounds.
func resolvedWorld(t *testing.T) (*writeWorld, *PR) {
	t.Helper()
	w, prs := busyWorld(t, 1, 90, 90)
	pr := prs[3000]
	for i := range pr.Threads.Nodes {
		pr.Threads.Nodes[i].Resolved = true
	}
	w.round()
	w.round()
	return w, pr
}

// #71bb: a deep round's pend held a whole second copy of each entity's resolved thread ids (and of its comment
// hashes whenever one comment moved), at the round's peak, the size boundState measures. A pend stores only what
// differs from its base. RED on 3919e2ad: every resolved id is in the state twice after a deep round.
func TestADeepRoundStoresEachResolvedThreadOnce(t *testing.T) {
	w, pr := resolvedWorld(t)
	bump(pr) // CI moved, say: read deep, nothing of the write fields moved
	w.round()
	s := string(mustJSON(w.st)) + string(w.forms["widget-pr-3000"]["cache"]) // #71gg D1: the base is the form's cache
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("PRRT_kwSYNTH3000%04d", i)
		if n := strings.Count(s, `"`+id+`"`); n != 1 {
			t.Fatalf("%s is %d times in the state after the deep round, want once", id, n)
		}
	}
	w.round() // the pend lands
	e := w.st.Entities["widget-pr-3000"]
	if e == nil || e.Base == nil || len(e.Base.Resolved) != 20 || e.Base.Resolved[0] != "PRRT_kwSYNTH30000000" || e.Base.Resolved[19] != "PRRT_kwSYNTH30000019" {
		t.Fatalf("after landing the base's resolved = %v, want the 20 threads", e.Base.Resolved)
	}
}

// The same for the comment hashes when ONE comment moved: the other 89 hashes are stored once; after landing the
// base holds all 90, the moved one with its new hash. RED on 3919e2ad: the 89 unchanged hashes are stored twice.
func TestADeepRoundWithOneCommentMovedStoresTheOthersOnce(t *testing.T) {
	w, pr := resolvedWorld(t)
	moved := &pr.Comments.Nodes[0]
	moved.Body, moved.UpdatedAt = "A review note 0 on change 3000, edited.", "2026-11-12T00:00:00Z"
	bump(pr)
	w.round()
	s := string(mustJSON(w.st)) + string(w.forms["widget-pr-3000"]["cache"]) // #71gg D1: the base is the form's cache
	for i := 1; i < 30; i++ {
		id := fmt.Sprintf("IC_kwSYNTH3000%06d", i)
		if n := strings.Count(s, `"`+id+`"`); n != 1 {
			t.Fatalf("%s is %d times in the state after the deep round, want once", id, n)
		}
	}
	w.round() // the pend lands
	e := w.st.Entities["widget-pr-3000"]
	if e == nil || e.Base == nil || len(e.Base.Comments) != 90 {
		t.Fatalf("after landing the base holds %d hashes, want 90", len(e.Base.Comments))
	}
	if h := e.Base.Comments["IC_kwSYNTH3000000000"]; h != hash12(moved.Body) {
		t.Fatalf("the moved comment's base hash = %q, want the new body's %q", h, hash12(moved.Body))
	}
	if h := e.Base.Comments["IC_kwSYNTH3000000001"]; h != hash12("A review note 1 on change 3000.") {
		t.Fatalf("an unchanged comment's base hash = %q", h)
	}
}

// The delta's other half: a comment deleted on GitHub leaves the base once the pend lands (its id was in the base
// and not in the agreement). Its 89 others keep their hashes.
func TestADeepRoundWithACommentDeletedDropsItsHash(t *testing.T) {
	w, pr := resolvedWorld(t)
	pr.Comments.Nodes = slices.Delete(pr.Comments.Nodes, 5, 6)
	pr.Comments.TotalCount--
	bump(pr)
	w.round()
	w.round() // the pend lands
	e := w.st.Entities["widget-pr-3000"]
	if e == nil || e.Base == nil || len(e.Base.Comments) != 89 {
		t.Fatalf("after landing the base holds %d hashes, want 89", len(e.Base.Comments))
	}
	if _, ok := e.Base.Comments["IC_kwSYNTH3000000005"]; ok {
		t.Fatalf("the deleted comment's hash stays in the base")
	}
}
