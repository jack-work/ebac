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

// overWorld is a state of padding entities with comment hashes to the given share of MaxState, plus entity "a"
// in a state episode since t0, read deep at t1.
func overWorld(t *testing.T, share float64) (*Result, *Entity, *syncer) {
	t.Helper()
	sy := &syncer{now: t0, logf: func(string, ...any) {}, p: Pass{Maintainer: "@maint"}}
	a := &Entity{DeepAt: t0}
	sy.overEnter("a", a, "state", "cut") // cut at t0
	t1 := t0.Add(HotEvery)
	sy.now, a.DeepAt = t1, t1 // a read deep since its cut, hashes back
	a.Base = &Base{Comments: map[string]string{"IC_A0000001": "0123456789ab"}}
	r := &Result{State: State{Entities: map[string]*Entity{"a": a}}}
	size := func() int { return len(mustJSON(r.State)) + len(mustJSON(r.Track)) }
	for i := 0; size() < int(share*float64(MaxState)); i++ {
		b := &Base{Comments: map[string]string{}}
		for j := 0; j < 100; j++ {
			b.Comments[fmt.Sprintf("IC_%04d%06d", i, j)] = "0123456789ab"
		}
		r.State.Entities[fmt.Sprintf("pad-%04d", i)] = &Entity{Base: b, DeepAt: t1}
	}
	return r, a, sy
}

// #71bb2 (ruling C, 12-01): an entity read deep since its last cut has its hashes back, so its over-bound.state
// episode ends on any round the state is <= MaxState, the 85% band included (live 12-01 19Z: state ~118.6 KB,
// 17 such entities held a stale alarm). One cleared ping each. RED on d083476: in the band nothing ends.
func TestAStateInTheBandEndsTheEpisodeOfAnEntityReadDeepSinceItsCut(t *testing.T) {
	for _, share := range []float64{0.905, 0.80, 0.97} {
		r, a, sy := overWorld(t, share)
		if n := len(mustJSON(r.State)) + len(mustJSON(r.Track)); n > MaxState {
			t.Fatalf("fixture %.3f: %d B, want <= %d", share, n, MaxState)
		}
		boundState(r, sy)
		if _, ok := a.Alarms["over-bound.state"]; ok || a.Over != nil {
			t.Fatalf("at %.3f of the bound, read deep since its cut: the episode stands (alarms %v)", share, a.Alarms)
		}
		if len(sy.cleared) != 1 || !strings.HasPrefix(sy.cleared[0], "a over-bound.state: cleared") {
			t.Fatalf("at %.3f: cleared %q, want one for a", share, sy.cleared)
		}
	}
}

// #71bb2 (ruling C): an entity NOT read deep since its last cut still has its hashes dropped, so its alarm is true
// and stays on a fitting round, in the band or under it (live 12-01 19Z: 25 such). Control arm of the row above.
func TestAFittingStateKeepsTheEpisodeOfAnEntityNotReadSinceItsCut(t *testing.T) {
	for _, share := range []float64{0.905, 0.80} {
		r, _, sy := overWorld(t, share)
		b := &Entity{DeepAt: t0}
		sy.overEnter("b", b, "state", "cut") // cut at t1 (sy.now), read deep last at t0: hashes still dropped
		r.State.Entities["b"] = b
		boundState(r, sy)
		if _, ok := b.Alarms["over-bound.state"]; !ok || b.Over["state"] == nil {
			t.Fatalf("at %.3f, b unread since its cut: the episode ended (alarms %v)", share, b.Alarms)
		}
	}
}

// #71bb hysteresis: a cut takes the state down to 85% of the bound, not just under it, so the next round's
// returning hashes do not cut again at once. RED on 8d4be373: cut to just under 100%.
func TestACutTakesTheStateDownToEightyFivePercent(t *testing.T) {
	r, _, sy := overWorld(t, 1.10)
	boundState(r, sy)
	if n := len(mustJSON(r.State)) + len(mustJSON(r.Track)); n > MaxState*85/100 {
		t.Fatalf("after the cut the state is %d B, want <= %d (85%% of MaxState)", n, MaxState*85/100)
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
	s := &syncer{p: Pass{Ours: "ours"}, now: t0, logf: func(string, ...any) {}}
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
