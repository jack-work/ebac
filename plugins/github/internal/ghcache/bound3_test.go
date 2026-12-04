package ghcache

import (
	"fmt"
	"strings"
	"testing"
)

// #71bb: a busy PR whose comments are mostly another author's (60 threads of review, a handful of ours) keeps the
// hashes of ours ONLY: another author's text is never edited, so it needs no edit base. RED on 8d4be373: the
// newest 20 of the others are kept too.
func TestABusyPRKeepsOnlyOurCommentHashes(t *testing.T) {
	w, prs := busyWorld(t, 1, 30+180, 5) // 30 conversation comments + 60 threads of 3; the first 5 ours
	w.round()
	w.round()
	for _, pr := range prs {
		bump(pr)
	}
	w.round()
	w.round()
	for k, e := range w.st.Entities {
		if e.Base == nil {
			t.Fatalf("%s: no base", k)
		}
		if n := len(e.Base.Comments); n != 5 {
			t.Fatalf("%s: base keeps %d comment hashes, want our 5 only", k, n)
		}
		for id := range e.Base.Comments {
			if !strings.HasPrefix(id, "IC_kwSYNTH") {
				t.Fatalf("%s: a hash of another author's comment %s", k, id)
			}
		}
	}
}

// boundBase alone, with literal numbers (a test written in MaxBaseOurs moves with it): 105 of ours keep exactly the
// newest 100 by created_at, and the 5 oldest raise over-bound.comments (mutants X7, X13).
func TestTheNewestHundredOfOursAreKept(t *testing.T) {
	g := GH{Comments: map[string]CachedComment{}}
	b := Base{Comments: map[string]string{}}
	for i := 0; i < 105; i++ { // IC_OURS0000 the oldest
		id := fmt.Sprintf("IC_OURS%04d", i)
		g.Comments[id] = CachedComment{Author: "ours", Body: "x", CreatedAt: fmt.Sprintf("2026-11-20T%02d:%02d:00Z", i/60, i%60)}
		b.Comments[id] = "h"
	}
	e := &Entity{}
	s := &syncer{p: Pass{Reviewers: testRV, Ours: "ours"}, now: t0, logf: func(string, ...any) {}}
	s.boundBase("k", e, &b, &g)
	if len(b.Comments) != 100 {
		t.Fatalf("kept %d of our 105, want 100", len(b.Comments))
	}
	for i := 0; i < 5; i++ {
		if _, ok := b.Comments[fmt.Sprintf("IC_OURS%04d", i)]; ok {
			t.Fatalf("the oldest IC_OURS%04d was kept over a newer one", i)
		}
	}
	if a := e.Alarms["over-bound.comments"]; !strings.HasPrefix(a.Detail, "5 of our comments") {
		t.Fatalf("alarm %+v, want 5 of ours left out", a)
	}
}
