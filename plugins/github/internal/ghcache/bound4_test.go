package ghcache

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// cutWorld is the cache as it stood at the 12-01 12:04Z cut (#71bb live check), production-shaped: entities in a
// state episode, ten of them read deep since their cut (their hashes of ours back, 60 each) and two not yet (no
// hashes; their keys sort first), entities outside any episode holding the measured hashes of ours (36, 35, 22, 22,
// 20 x5, 11, 7, 6, 4, 4, 3) plus one busy PR holding 100, and entities with resolved thread ids only (no comment
// hash: nothing a cut can take) padding the state to size bytes.
func cutWorld(t *testing.T, size int) (*Result, *syncer, map[string]bool) {
	t.Helper()
	logs := []string{}
	sy := &syncer{now: t0, logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }, p: Pass{Maintainer: "@maint"}}
	r := &Result{State: State{Entities: map[string]*Entity{}}}
	hashed := func(k string, n int) *Entity {
		b := &Base{Comments: map[string]string{}}
		for j := 0; j < n; j++ {
			b.Comments[fmt.Sprintf("PRRC_kwSYNTH%s%04d", k, j)] = "0123456789ab"
		}
		e := &Entity{Base: b, DeepAt: t0}
		r.State.Entities[k] = e
		return e
	}
	episode := map[string]bool{}
	for i := 0; i < 2; i++ { // cut earlier, not read deep since: no hashes
		k := fmt.Sprintf("a-cut-%d", i)
		e := &Entity{Base: &Base{}, DeepAt: t0}
		sy.overEnter(k, e, "state", "cut")
		r.State.Entities[k], episode[k] = e, true
	}
	for i := 0; i < 10; i++ { // cut earlier, read deep since: 60 of ours back
		k := fmt.Sprintf("restored-%d", i)
		e := hashed(k, 60)
		sy.overEnter(k, e, "state", "cut")
		episode[k] = true
	}
	hashed("busy", 100)
	for i, n := range []int{36, 35, 22, 22, 20, 20, 20, 20, 20, 11, 7, 6, 4, 4, 3} {
		hashed(fmt.Sprintf("standing-%02d", i), n)
	}
	for i := 0; stateSize(r) < size; i++ {
		var res []string
		for j := 0; j < 20; j++ {
			res = append(res, fmt.Sprintf("PRRT_kwSYNTH%04d%04d", i, j))
		}
		r.State.Entities[fmt.Sprintf("pad-%04d", i)] = &Entity{Base: &Base{Resolved: res}, DeepAt: t0}
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("logs: %v", logs)
		}
	})
	return r, sy, episode
}

func stateSize(r *Result) int { return len(mustJSON(r.State)) + len(mustJSON(r.Track)) }

func restoredBytes(t *testing.T) int {
	t.Helper()
	r, _, _ := cutWorld(t, 0)
	n := stateSize(r)
	for i := 0; i < 10; i++ {
		r.State.Entities[fmt.Sprintf("restored-%d", i)].Base.Comments = nil
	}
	return n - stateSize(r)
}

// newlyAlarmed: the entities outside an episode before the cut that carry over-bound.state after it, sorted.
func newlyAlarmed(r *Result, episode map[string]bool) []string {
	var ks []string
	for k, e := range r.State.Entities {
		if _, ok := e.Alarms["over-bound.state"]; ok && !episode[k] {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	return ks
}

// #71bb live check (12-01 12:04Z: 9 new over-bound.state alarms, 5 on entities not even read that round): when
// the hashes a deep read brought back to entities already in a state episode are enough to take the state down to
// 85%, those are cut again (no new alarm) and no entity outside an episode is cut. RED on 3919e2ad: the busy PR
// holding 100 hashes, outside any episode, is cut first and alarmed.
func TestACutTakesTheEntitiesAlreadyInAnEpisodeFirst(t *testing.T) {
	r, sy, episode := cutWorld(t, MaxState+1000)
	if n := stateSize(r); n <= MaxState {
		t.Fatalf("fixture: state %d B, want past %d", n, MaxState)
	}
	boundState(r, sy)
	if got := newlyAlarmed(r, episode); len(got) != 0 {
		t.Fatalf("newly alarmed %v, want none: the restored entities' hashes suffice", got)
	}
	if n := stateSize(r); n > MaxStateLeave {
		t.Fatalf("after the cut the state is %d B, want <= %d", n, MaxStateLeave)
	}
	if n := len(r.State.Entities["busy"].Base.Comments); n != 100 {
		t.Fatalf("busy keeps %d hashes, want its 100", n)
	}
}

// The other arm: when the restored entities' hashes are not enough, the cut goes on to the largest holder outside
// an episode, and only as far as it must: exactly the busy PR is newly alarmed; the 36-hash one keeps its hashes.
func TestACutPastTheEpisodeTakesTheLargestHolderOnly(t *testing.T) {
	r, sy, episode := cutWorld(t, MaxStateLeave+restoredBytes(t)+2000) // 2000 B more than the restored hold; busy holds ~3.8 KB
	if n := stateSize(r); n <= MaxState {
		t.Fatalf("fixture: state %d B, want past %d", n, MaxState)
	}
	boundState(r, sy)
	if got := newlyAlarmed(r, episode); !slices.Equal(got, []string{"busy"}) {
		t.Fatalf("newly alarmed %v, want [busy]", got)
	}
	if n := len(r.State.Entities["standing-00"].Base.Comments); n != 36 {
		t.Fatalf("standing-00 keeps %d hashes, want its 36", n)
	}
	if n := stateSize(r); n > MaxStateLeave {
		t.Fatalf("after the cut the state is %d B, want <= %d", n, MaxStateLeave)
	}
}

// #71bb F3: a cut logs the state's size before and after and how many entities it cut and newly alarmed, so the
// next spike is measured, not inferred. RED on 3919e2ad: a cut that fits logs nothing.
func TestACutLogsItsSizeAndCount(t *testing.T) {
	r, sy, episode := cutWorld(t, MaxStateLeave+restoredBytes(t)+2000) // the restored and busy are cut
	var logs []string
	sy.logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	had := map[string]bool{}
	for k, e := range r.State.Entities {
		had[k] = len(e.Base.Comments) > 0
	}
	n0 := stateSize(r)
	boundState(r, sy)
	cut := 0 // a second instrument: the entities that held hashes and hold none now
	for k, e := range r.State.Entities {
		if had[k] && len(e.Base.Comments) == 0 {
			cut++
		}
	}
	if cut != 11 {
		t.Fatalf("fixture: %d entities cut, want the 10 restored and busy", cut)
	}
	want := fmt.Sprintf("state %d B past its bound 131072 B: comment hashes of 11 entit(y/ies) dropped (1 newly alarmed), %d B after", n0, stateSize(r))
	_ = episode
	if !slices.Equal(logs, []string{want}) {
		t.Fatalf("logs %q, want [%q]", logs, want)
	}
}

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
	s := string(mustJSON(w.st))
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
	s := string(mustJSON(w.st))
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

// Ruling 12-01 (#71bb live check): a stuck state episode alarms once on entering and once on leaving, never per
// round. A busy entity cut, read deep and cut again for two more rounds raises one over-bound.state in all; the
// round it is read deep and fits clears it once.
func TestAStickyStateEpisodeRaisesOnceAndClearsOnce(t *testing.T) {
	r := &Result{State: State{Entities: map[string]*Entity{}}}
	k := &Entity{Base: &Base{}, DeepAt: t0}
	r.State.Entities["busy"] = k
	restore := func() {
		k.Base.Comments = map[string]string{}
		for j := 0; j < 600; j++ {
			k.Base.Comments[fmt.Sprintf("PRRC_kwSYNTHbusy%04d", j)] = "0123456789ab"
		}
	}
	restore()
	held := stateSize(r)
	k.Base.Comments = nil
	held -= stateSize(r)
	for i := 0; stateSize(r) < MaxStateLeave-1000; i++ { // fits without busy's hashes, past MaxState with them
		var res []string
		for j := 0; j < 20; j++ {
			res = append(res, fmt.Sprintf("PRRT_kwSYNTH%04d%04d", i, j))
		}
		r.State.Entities[fmt.Sprintf("pad-%04d", i)] = &Entity{Base: &Base{Resolved: res}, DeepAt: t0}
	}
	if n := stateSize(r) + held; n <= MaxState {
		t.Fatalf("fixture: %d B with busy's hashes, want past %d", n, MaxState)
	}
	count := func(ss []string) (n int) {
		for _, s := range ss {
			if strings.Contains(s, "busy over-bound.state") {
				n++
			}
		}
		return n
	}
	for i, want := range []struct {
		restore         bool
		raised, cleared int
	}{{true, 1, 0}, {true, 0, 0}, {true, 0, 0}, {false, 0, 1}} {
		now := t0.Add(time.Duration(i) * HotEvery)
		k.DeepAt = now
		if want.restore {
			restore()
		}
		sy := &syncer{now: now, logf: func(string, ...any) {}, p: Pass{Maintainer: "@maint"}}
		boundState(r, sy)
		if got, gotC := count(sy.raised), count(sy.cleared); got != want.raised || gotC != want.cleared {
			t.Fatalf("round %d: %d raised, %d cleared; want %d, %d", i, got, gotC, want.raised, want.cleared)
		}
	}
	if _, ok := k.Alarms["over-bound.state"]; ok || k.Over != nil {
		t.Fatalf("after leaving the alarm stands: %v", k.Alarms)
	}
}
