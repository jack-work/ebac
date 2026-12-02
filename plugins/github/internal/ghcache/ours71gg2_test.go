package ghcache

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// #71gg follow-up (12-02, 1:16 AM ET, the live cache on e921779): the five
// missing PRs of ours sat in runtime.gh_cache.idle. The #71y idle path had
// retired them for creates and issue enrols ("held only by an author rule";
// it never excluded PRs authored by Ours), and an idle PR stays out while
// its updatedAt and head are unmoved, which a PR waiting on review never
// moves: never fresh, so the slice never saw them. A PR of ours is now never
// idled, and an idle one the Ours author search still finds comes back.

// idleOurs parks PR n in State.Idle at its current mark (unmoved since).
func idleOurs(w *capWorld, n int, at time.Time) {
	m := w.gh.fakeGH.prs[capRepo][n].Mark()
	if w.st.Idle == nil {
		w.st.Idle = map[string]IdlePR{}
	}
	w.st.Idle[ChildKey(capRepo, n)] = IdlePR{UpdatedAt: m.UpdatedAt, Head: m.Head, At: at}
}

// RED if a quiet PR of ours parked by #71y stays out, or comes back by
// retiring a PR rather than the longest-idle clean issue of ours.
func TestAQuietIdlePROfOursComesBackAndTakesAnIdleIssuesSlot(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	idleOurs(w, 200, now.Add(-5*time.Hour)) // unmoved since it was parked
	// A held PR of someone else's, held only by its author search and idle
	// the longest of all: the one a #71y retire would take.
	reserve := 2
	w.cfg.ReserveOurs = &reserve
	w.cfg.Rules[0].Author = append(w.cfg.Rules[0].Author, "someone-else")
	fg := w.gh.fakeGH
	fg.prs[capRepo][6] = synthPR(t, 6, "someone-else", nil, false, 0)
	fg.search["repo:"+capRepo+" is:pr is:open author:someone-else"] = []int{6}
	k6 := ChildKey(capRepo, 6)
	w.kids[k6] = fmt.Sprintf("@%08d", 999)
	w.st.Entities[k6] = &Entity{Repo: capRepo, N: 6, State: "OPEN", Digest: "d", MarkAt: now.Add(-time.Minute), Since: now.Add(-100 * time.Hour),
		Seen: now.Add(-time.Minute), Tier: "hot", AuthorOnly: true}
	r := w.run(t, now, false)
	if !evTracked(w, 200) || !evTracked(w, 201) || !evTracked(w, 6) {
		t.Fatalf("#200 %v, #201 %v, #6 %v tracked: want all three (log %s)", evTracked(w, 200), evTracked(w, 201), evTracked(w, 6), evLog(r))
	}
	if got := slices.Sorted(slices.Values(retires(r))); !slices.Equal(got, []string{IssueKey(capRepo, 501), IssueKey(capRepo, 502)}) {
		t.Fatalf("retires %v, want only %s and %s (idle issues of ours, never a PR): log %s", got, IssueKey(capRepo, 501), IssueKey(capRepo, 502), evLog(r))
	}
	if _, still := w.st.Idle[ChildKey(capRepo, 200)]; still {
		t.Fatalf("#200 is tracked again but still remembered as idle")
	}
}

// RED if, at a cap full of PRs of ours, a waiting create retires one of them
// (#71y may idle only a PR that is not ours).
func TestAWaitingCreateNeverIdlesAPROfOurs(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, reserve: 30, ttl: 6 * time.Hour}, now)
	w.ours = evOurs // the live PRs' author ("our-author") is ours
	iss := map[int]*Issue{}
	for _, n := range seq(500, 30) {
		iss[n] = synthIssue(n, evOurs, "b")
	}
	w.gh.fakeGH.issues = map[string]map[int]*Issue{capRepo: iss}
	r := w.run(t, now, false)
	for _, k := range retires(r) {
		if strings.Contains(k, "-pr-") {
			t.Fatalf("retired PR %s of ours for a create: log %s", k, evLog(r))
		}
	}
	if len(w.st.Idle) != 0 {
		t.Fatalf("idle %v: no PR of ours may be parked", w.st.Idle)
	}
}

// RED if an unmoved idle PR that is NOT ours comes back (today's behaviour
// kept: it stays out until its updatedAt or head moves).
func TestAnUnmovedIdlePRNotOfOursStaysOut(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	w := evWorld(t, now, "someone-else")
	idleOurs(w, 200, now.Add(-5*time.Hour))
	r := w.run(t, now, false)
	if evTracked(w, 200) {
		t.Fatalf("#200 (not ours, unmoved) came back: log %s", evLog(r))
	}
	if _, still := w.st.Idle[ChildKey(capRepo, 200)]; !still {
		t.Fatalf("#200 forgotten as idle: %v", w.st.Idle)
	}
}
