package ghcache

import (
	"encoding/json"
	"strings"
	"testing"
)

// #157 part A: the sync renders the whole path from the parent chain the cache holds; a chain it
// cannot walk renders no title (GitHub's title is kept, never a shorter path).

func px(k, n, parent int, summary string) json.RawMessage {
	m := map[string]any{"topic": "T", "k": k, "n": n, "parent": parent, "summary": summary, "delivers": "D", "status": "claimed"}
	if k == 0 {
		m["status"] = "split"
		m["children"] = []map[string]any{{"number": 999, "k": 1}}
		if n < 1 {
			m["n"] = 1
		}
	}
	b, _ := json.Marshal(m)
	return b
}

func TestTitleFromTheParentChain(t *testing.T) {
	forms := map[int]json.RawMessage{
		100: px(0, 5, 0, "root"),   // [0-5]
		102: px(2, 5, 100, "two"),  // [2-5]
		200: px(0, 3, 102, "sub"),  // [2-5][0-3]
		201: px(1, 3, 200, "leaf"), // [2-5][1-3]
	}
	get := func(n int) (json.RawMessage, bool) { r, ok := forms[n]; return r, ok }
	for n, want := range map[int]string{100: "[T][0-5] root", 102: "[T][2-5] two", 200: "[T][2-5][0-3] sub", 201: "[T][2-5][1-3] leaf"} {
		r, err := renderPraxisAt(forms[n], n, get)
		if err != nil {
			t.Fatalf("#%d: %v", n, err)
		}
		if r.Title != want {
			t.Errorf("#%d: title %q, want %q", n, r.Title, want)
		}
	}
	// the sub-tree's root form is not held: no title (keep GitHub's)
	delete(forms, 102)
	r, err := renderPraxisAt(forms[201], 201, get)
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "" || !strings.Contains(r.Body, "Part of #200") {
		t.Errorf("broken chain: title %q (want none), body %q", r.Title, r.Body)
	}
	// a parent outside praxis heads the chain: the title renders from there
	forms[102] = json.RawMessage(`{}`)
	if r, _ := renderPraxisAt(forms[201], 201, get); r.Title != "[T][1-3] leaf" {
		t.Errorf("non-praxis ancestor: title %q, want %q", r.Title, "[T][1-3] leaf")
	}
	// a cycle never loops and never guesses
	forms[100] = px(0, 5, 201, "root")
	forms[102] = px(2, 5, 100, "two")
	if r, _ := renderPraxisAt(forms[201], 201, get); r.Title != "" {
		t.Errorf("cycle: title %q, want none", r.Title)
	}
}

func TestRenderEpochIsBumpedForWholePathTitles(t *testing.T) {
	if RenderEpoch < 2 {
		t.Fatalf("RenderEpoch = %d: the whole-path title must re-judge every praxis issue once (want >= 2)", RenderEpoch)
	}
}

// #170: a split piece's stack and the whole-path stack lines change the body of unchanged keys.
func TestRenderEpochIsBumpedForSplitPieceStacks(t *testing.T) {
	if RenderEpoch < 3 {
		t.Fatalf("RenderEpoch = %d: the split-piece stack must re-judge every praxis issue once (want >= 3)", RenderEpoch)
	}
}
