package ghcache

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// titlen-b: a pre-rule split piece directly under an issue 0 carries its CHILDREN's stack size as its
// own praxis.n (live 12-05: one piece n 15 with children up to k 15, another n 12 with a child k 12,
// both under the root of n 7). Since RenderEpoch 4 its own [k-n] shows the issue 0's n (7), but the
// validator then judged its children against 7 as well ('child #1 has k = 8, outside 1..7') and
// refused the render, so the piece's title stayed [2-15]. Position n (own [k-n], 'Stack: k of n') and
// stack n (the children's k range and their [k-n] lines) are different numbers. Values invented.

func pxKids(k, n, parent int, status string, ks ...int) json.RawMessage {
	m := map[string]any{"topic": "T", "k": k, "n": n, "parent": parent, "summary": "s" + strconv.Itoa(k), "delivers": "D", "status": status}
	var cs []map[string]any
	for _, ck := range ks {
		cs = append(cs, map[string]any{"number": 9000 + ck, "k": ck})
	}
	if len(cs) > 0 {
		m["children"] = cs
	}
	b, _ := json.Marshal(m)
	return b
}

func TestASplitPieceUnderAnIssueZeroJudgesItsChildrenAgainstItsOwnStack(t *testing.T) {
	forms := map[int]json.RawMessage{
		100: pxKids(0, 7, 0, "split", 1, 2, 3, 4, 5, 6, 7),
		102: pxKids(2, 15, 100, "split", 6, 8, 9, 10, 14, 15), // pre-rule split: own n = its stack (15)
		104: pxKids(4, 12, 100, "split", 2, 7, 12),
		108: pxKids(8, 15, 102, "claimed"),
	}
	get := func(n int) (json.RawMessage, bool) { r, ok := forms[n]; return r, ok }
	for n, w := range map[int]struct{ title, stack, child string }{
		102: {"[T][2-7] s2", "Stack: 2 of 7", "- [2-7][8-15] #9008"},
		104: {"[T][4-7] s4", "Stack: 4 of 7", "- [4-7][12-12] #9012"},
	} {
		r, err := renderPraxisAt(forms[n], n, get)
		if err != nil {
			t.Fatalf("#%d refused: %v", n, err)
		}
		if r.Title != w.title {
			t.Errorf("#%d: title %q, want %q", n, r.Title, w.title)
		}
		if !strings.Contains(r.Body, w.stack+"\n") {
			t.Errorf("#%d body must say %q: %q", n, w.stack, r.Body)
		}
		if !strings.Contains(r.Body, w.child) {
			t.Errorf("#%d body must list %q: %q", n, w.child, r.Body)
		}
	}
	r, err := renderPraxisAt(forms[108], 108, get)
	if err != nil {
		t.Fatalf("#108: %v", err)
	}
	if r.Title != "[T][2-7][8-15] s8" {
		t.Errorf("#108: title %q, want %q", r.Title, "[T][2-7][8-15] s8")
	}
}

// The child range is still judged: against the piece's own stack (its stored n), never wider.
func TestASplitPieceStillRefusesAChildPastItsOwnStack(t *testing.T) {
	forms := map[int]json.RawMessage{
		100: pxKids(0, 7, 0, "split", 1, 2, 3, 4, 5, 6, 7),
		102: pxKids(2, 15, 100, "split", 8, 16),
	}
	get := func(n int) (json.RawMessage, bool) { r, ok := forms[n]; return r, ok }
	_, err := renderPraxisAt(forms[102], 102, get)
	if err == nil || !strings.Contains(err.Error(), "child #9016 has k = 16, outside 1..15") {
		t.Fatalf("a child k 16 under a stack of 15 must be refused naming 1..15, got %v", err)
	}
}

func TestRenderEpochIsBumpedForPositionAndStackN(t *testing.T) {
	if RenderEpoch < 5 {
		t.Fatalf("RenderEpoch = %d: the refused split pieces and their stack lines must re-judge once (want >= 5)", RenderEpoch)
	}
}
