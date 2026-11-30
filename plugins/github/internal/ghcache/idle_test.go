package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// #71y (11-30 13:56Z, the live cache): every one of the 90 slots LIVE, 37 our open
// issues + 53 open PRs, none ended: #71w's create could evict only an ended
// form, so creates waited. A create that finds the cap full now takes the
// slot of the PR idle the longest that only an author search holds, whatever
// the PR count; that PR comes back when its updatedAt or head moves.

var idleNow = time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)

// idleWorld: live PRs idle in number order (the lowest idle the longest, all
// past the 48 h since they were tracked), ours held, one create waiting.
func idleWorld(t *testing.T, cc capCase) *capWorld {
	t.Helper()
	w := newCapWorld(t, cc, idleNow)
	// Our issues answer their marks (a full round after the first reads them).
	iss := map[int]*Issue{}
	for _, n := range append(append(append([]int{}, cc.ours...), seq(1000, 20)...), cc.explicit...) {
		iss[n] = synthIssue(n, "ours", "b")
	}
	w.gh.fakeGH.issues = map[string]map[int]*Issue{capRepo: iss}
	for i, n := range cc.live {
		w.st.Entities[ChildKey(capRepo, n)].DeepAt = idleNow.Add(-40*time.Hour + time.Duration(i)*time.Minute)
	}
	return w
}

func held(w *capWorld, n int) bool { _, ok := w.kids[ChildKey(capRepo, n)]; return ok }

// The backlog row: 60 author-only PRs + 30 our issues + 1 waiting create ->
// the longest-idle author-only PR retires and the create mints in the same
// round; and the live shape (53 PRs < max - reserve, 37 ours) the same.
func TestIdleAWaitingCreateRetiresTheLongestIdleAuthorOnlyPR(t *testing.T) {
	for _, c := range []struct {
		name       string
		prs, ours  int
		wantRetire int
	}{{"backlog-row", 60, 30, 1}, {"live-11-30", 53, 37, 1}} {
		t.Run(c.name, func(t *testing.T) {
			w := idleWorld(t, capCase{live: seq(1, c.prs), ours: seq(500, c.ours), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
			r := w.run(t, idleNow, false)
			if len(w.cg.mutations) != 1 {
				t.Fatalf("creates posted %d (want 1, this round): log %v", len(w.cg.mutations), r.Log)
			}
			got := retires(r)
			if len(got) != c.wantRetire || got[0] != ChildKey(capRepo, 1) {
				t.Fatalf("retires %v (want only the longest-idle %s)", got, ChildKey(capRepo, 1))
			}
			if _, ok := w.st.Idle[ChildKey(capRepo, 1)]; !ok {
				t.Fatalf("the retired PR is not remembered as idle: %v", w.st.Idle)
			}
			if waitingAlarm(w.reg, "000000000001") != nil {
				t.Fatal("the create still alarms as waiting")
			}
		})
	}
}

// A PR a label rule holds too is never retired: with only such PRs live the
// create waits (and alarms from its second round, #71w).
func TestIdleALabelMatchedPRIsNeverRetired(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 60), labeled: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	for i := range 2 {
		r := w.run(t, idleNow.Add(time.Duration(i)*(HotEvery+time.Minute)), false)
		if got := retires(r); len(got) != 0 {
			t.Fatalf("round %d retired %v: a label-held PR never yields", i+1, got)
		}
	}
	if len(w.cg.mutations) != 0 || waitingAlarm(w.reg, "000000000001") == nil {
		t.Fatalf("posted %d, alarm %v (want 0 and the create-waiting alarm)", len(w.cg.mutations), waitingAlarm(w.reg, "000000000001"))
	}
	// One author-only PR among them is the one that yields.
	w2 := idleWorld(t, capCase{live: seq(1, 60), labeled: seq(1, 59), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	r := w2.run(t, idleNow, false)
	if got := retires(r); len(got) != 1 || got[0] != ChildKey(capRepo, 60) {
		t.Fatalf("retires %v (want only the author-only %s, though it is idle the shortest)", got, ChildKey(capRepo, 60))
	}
}

// A PR with a pending write on its form, or an open alarm, is never retired:
// the next idle one yields instead.
func TestIdleAPRWithAPendingWriteOrAlarmIsNeverRetired(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	k1, k2 := ChildKey(capRepo, 1), ChildKey(capRepo, 2)
	// PR 1: the seat flipped draft on its form; the base says not draft: a write is pending.
	w.st.Entities[k1].Base = &Base{Labels: []string{}}
	w.owned = map[string]map[string]json.RawMessage{k1: {"gh": json.RawMessage(`{"number":1,"draft":true,"labels":[]}`)}}
	// PR 2: an alarm the seat has not acked.
	w.st.Entities[k2].Alarms = map[string]Alarm{"conflict.labels": {At: "2026-11-30T13:00:00Z", Detail: "x"}}
	r := w.run(t, idleNow, false)
	if got := retires(r); len(got) != 1 || got[0] != ChildKey(capRepo, 3) {
		t.Fatalf("retires %v (want %s: PR 1 has a pending write, PR 2 an alarm)", got, ChildKey(capRepo, 3))
	}
}

// A retired PR stays out while it does not move, comes back the round its
// updatedAt moves (taking the next idle PR's slot), and is no longer idle.
func TestIdleARetiredPRComesBackWhenItMoves(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	at := idleNow
	w.run(t, at, false)
	if held(w, 1) {
		t.Fatal("round 1 did not retire PR 1")
	}
	at = at.Add(HotEvery + time.Minute)
	if r := w.run(t, at, false); held(w, 1) || len(retires(r)) != 0 {
		t.Fatalf("an unmoved idle PR came back (held %v) or something retired: %v", held(w, 1), retires(r))
	}
	w.gh.fakeGH.prs[capRepo][1].UpdatedAt = "2026-11-30T14:07:00Z" // a comment, a push, a label: it moved
	at = at.Add(HotEvery + time.Minute)
	r := w.run(t, at, false)
	if !held(w, 1) {
		t.Fatalf("the moved PR did not come back: log %s", strings.Join(r.Log, "\n"))
	}
	if got := retires(r); len(got) != 1 || got[0] != ChildKey(capRepo, 2) {
		t.Fatalf("retires %v (want the next idle %s to make room)", got, ChildKey(capRepo, 2))
	}
	if _, ok := w.st.Idle[ChildKey(capRepo, 1)]; ok {
		t.Fatal("the returned PR is still idle")
	}
	if len(w.kids) != 90 {
		t.Fatalf("%d forms (want the cap, 90)", len(w.kids))
	}
}

// wick-cymbal's guard: a create still takes an idle PR's slot when that
// leaves fewer than MinTrackedPRs PRs, and the register says our issues crowd
// the PRs out (one alarm naming the count).
func TestIdleIssuesCrowdingPRsAlarm(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 25), ours: seq(500, 65), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	r := w.run(t, idleNow, false)
	if len(w.cg.mutations) != 1 || len(retires(r)) != 1 {
		t.Fatalf("posted %d, retired %v (want 1 and 1: the guard does not stop the create)", len(w.cg.mutations), retires(r))
	}
	al, _ := w.reg["alarm"].(map[string]any)
	cr, _ := al[AlarmIssuesCrowding].(map[string]any)
	v := fmt.Sprint(cr["prs"])
	if cr == nil || !strings.Contains(v, "65 our issues") {
		t.Fatalf("issues-crowding alarm %v (want one naming 65 our issues)", v)
	}
	// 60 PRs left after the retire: no crowding alarm.
	w2 := idleWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	w2.run(t, idleNow, false)
	if al2, _ := w2.reg["alarm"].(map[string]any); al2[AlarmIssuesCrowding] != nil {
		t.Fatalf("crowding alarm with 59 PRs tracked: %v", al2[AlarmIssuesCrowding])
	}
}

// An unmoved idle PR stays out even with a slot free: only a move brings it
// back (the slot stays for the next create).
func TestIdleAnUnmovedIdlePRStaysOutWithRoom(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour})
	w.run(t, idleNow, false)
	k := IssueKey(capRepo, 500) // one issue of ours leaves: a slot is free
	delete(w.kids, k)
	delete(w.st.OurIssues, k)
	delete(w.st.Entities, k)
	w.run(t, idleNow.Add(HotEvery+time.Minute), false)
	if held(w, 1) {
		t.Fatal("an unmoved idle PR came back into a free slot")
	}
}

// #71z (11-30 21:34Z): issues an explicit rule asks for by number at a full
// cap never minted and raised nothing. An explicit-rule entity is demand: it
// takes the slot of the longest-idle author-only PR and mints that round.
func TestIdleAnExplicitRuleEntityTakesAnIdleSlot(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), explicit: []int{2000, 2001}, max: 90, reserve: 30, ttl: 6 * time.Hour})
	r := w.run(t, idleNow, false)
	got := strings.Join(retires(r), ",")
	if got != ChildKey(capRepo, 1)+","+ChildKey(capRepo, 2) && got != ChildKey(capRepo, 2)+","+ChildKey(capRepo, 1) {
		t.Fatalf("retires %q (want the two longest-idle author-only PRs 1 and 2)", got)
	}
	for _, n := range []int{2000, 2001} {
		if _, ok := w.kids[IssueKey(capRepo, n)]; !ok {
			t.Fatalf("explicit issue %d did not mint this round: log %s", n, strings.Join(r.Log, "\n"))
		}
	}
	if al, _ := w.reg["alarm"].(map[string]any); al[AlarmExplicitWaiting] != nil {
		t.Fatalf("explicit-waiting alarm with the entities minted: %v", al[AlarmExplicitWaiting])
	}
}

// No author-only PR to retire (every live PR label-held): the explicit-rule
// entity waits and the register carries one alarm naming it.
func TestIdleAnExplicitRuleEntityWithNoIdleSlotAlarms(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 60), labeled: seq(1, 60), ours: seq(500, 30), explicit: []int{2000}, max: 90, reserve: 30, ttl: 6 * time.Hour})
	r := w.run(t, idleNow, false)
	if len(retires(r)) != 0 {
		t.Fatalf("retired %v: a label-held PR never yields", retires(r))
	}
	if _, ok := w.kids[IssueKey(capRepo, 2000)]; ok {
		t.Fatal("the explicit issue minted past the cap")
	}
	al, _ := w.reg["alarm"].(map[string]any)
	ew, _ := al[AlarmExplicitWaiting].(map[string]any)
	if ew == nil || ew[IssueKey(capRepo, 2000)] == nil {
		t.Fatalf("explicit-waiting alarm %v (want one naming %s)", al[AlarmExplicitWaiting], IssueKey(capRepo, 2000))
	}
}
