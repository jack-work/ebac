package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// #71gg D4b (the 5-min front tier, 12-03 22:02-22:20Z, reverted at ebac 168 pts/h): two causes, each a row here.
// (1) every 5-min round asked ~84 marks: the 50 issues of ours were hard-coded hot (5 min) and the 7 idle issues of
// ours were asked every round; (2) 28 of a round's 40 deep reads moved nothing but mergeable: GitHub resets it (and
// merge_state) to UNKNOWN on every open PR when the base branch moves. Fixtures are synthetic (acme/widget).

// issueMarkAsked says whether calls asked issue n's mark (the marks query's issue alias, not a deep read).
func issueMarkAsked(calls []string, n int) bool {
	alias := fmt.Sprintf(" i%d: issue(number:%d){%s}", n, n, issueMarkSel)
	for _, q := range calls {
		if strings.Contains(q, alias) {
			return true
		}
	}
	return false
}

// Row (1): 27 front PRs, 50 held issues of ours (hot in the state from before), 7 idle issues of ours; rounds every
// 5 min for an hour. An issue of ours is asked its mark at the warm cadence (30, 60 min), never every tick; an idle
// issue at most every 30 min (0, 30, 60 min); a quiet round asks the 27 front PRs only. RED on c4004255: the held
// issue is asked at every round from 5 min on and the idle issue at every round.
func TestD4BIssuesOfOursAreAskedHalfHourlyNotEveryTick(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: seq(1, 27), ours: seq(500, 50), max: 100, ttl: 6 * time.Hour})
	w.cfg.Rules[0].Tier = "front"
	for _, n := range seq(500, 50) {
		w.st.Entities[IssueKey(capRepo, n)].Epoch = DeepEpoch // read at today's epoch: no catch-up deep read moves its mark time
	}
	w.st.IdleIssues = map[string]*IdleIssue{}
	for i := range 7 {
		n := 9000 + i
		is := synthIssue(n, evOurs, "b") // idle, unmoved since archived
		w.gh.fakeGH.issues[capRepo][n] = is
		w.st.IdleIssues[IssueKey(capRepo, n)] = &IdleIssue{Ref: Ref{Repo: capRepo, N: n, Issue: true}, UpdatedAt: is.UpdatedAt, At: d2Now,
			Entity: &Entity{Kind: KindIssue, Repo: capRepo, N: n}}
		if w.archived == nil {
			w.archived = map[string]model.ArchivedChild{}
		}
		w.archived[IssueKey(capRepo, n)] = model.ArchivedChild{ID: fmt.Sprintf("@idle%04d", n), Until: d2Now.Add(model.ChildLease)} // its form kept archived
	}
	var held500, idle9000 []time.Duration
	dueAt := map[time.Duration]int{}
	for at := time.Duration(0); at <= time.Hour; at += HotEvery {
		before := len(w.gh.fakeGH.calls)
		r := w.run(t, d2Now.Add(at), false)
		calls := w.gh.fakeGH.calls[before:]
		if issueMarkAsked(calls, 500) {
			held500 = append(held500, at)
		}
		if issueMarkAsked(calls, 9000) {
			idle9000 = append(idle9000, at)
		}
		dueAt[at] = r.Telemetry.Due
	}
	if got := fmt.Sprint(held500); got != "[30m0s 1h0m0s]" {
		t.Fatalf("held issue of ours #500 asked at %s, want [30m0s 1h0m0s] (warm)", got)
	}
	if got := fmt.Sprint(idle9000); got != "[0s 30m0s 1h0m0s]" {
		t.Fatalf("idle issue of ours #9000 asked at %s, want [0s 30m0s 1h0m0s]", got)
	}
	for _, at := range []time.Duration{10 * time.Minute, 20 * time.Minute, 45 * time.Minute} {
		if dueAt[at] != 27 {
			t.Fatalf("quiet round at %v: %d due, want 27 (the front PRs alone): all %v", at, dueAt[at], dueAt)
		}
	}
	if e := w.st.Entities[IssueKey(capRepo, 500)]; e == nil || e.Tier != "warm" {
		t.Fatalf("held issue of ours #500: %+v, want tier warm (re-tiered from hot)", e)
	}
}

// stormMerge is the base-branch storm: round i's mergeable / merge_state for every PR (GitHub resets to UNKNOWN and
// recomputes lazily, so a PR alternates between looks).
var stormMerge = [][2]string{
	{"UNKNOWN", "UNKNOWN"}, {"MERGEABLE", "BLOCKED"}, {"UNKNOWN", "UNKNOWN"}, {"CONFLICTING", "DIRTY"},
	{"UNKNOWN", "UNKNOWN"}, {"MERGEABLE", "BEHIND"},
}

// Row (2): a main-moves storm on 40 held PRs, settled CI, nothing else moving: mergeable / merge_state flip every
// round for six rounds: 0 deep reads; a computed value is written into gh from the mark (the last: MERGEABLE /
// BEHIND), UNKNOWN never is. RED on c4004255: every PR read deep in every round whose value is computed.
func TestD4BAMainMovesStormCostsNoDeepRead(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: seq(1, 40), max: 100, ttl: 6 * time.Hour})
	w.run(t, d2Now, false) // first reads: every PR deep once, forms written
	fg := w.gh.fakeGH
	at := d2Now
	for i, mm := range stormMerge {
		at = at.Add(HotEvery)
		for _, n := range seq(1, 40) {
			fg.prs[capRepo][n].Mergeable, fg.prs[capRepo][n].MergeSt = mm[0], mm[1]
		}
		before := len(fg.calls)
		r := w.run(t, at, false)
		deep := 0
		for _, n := range seq(1, 40) {
			deep += deepOf(fg.calls[before:], n)
		}
		if deep != 0 {
			t.Fatalf("storm round %d (%s/%s): %d deep read(s), want 0: log %s", i+1, mm[0], mm[1], deep, evLog(r))
		}
	}
	for _, n := range []int{1, 40} {
		var g GH
		if err := json.Unmarshal(w.owned[ChildKey(capRepo, n)]["gh"], &g); err != nil {
			t.Fatal(err)
		}
		if g.Mergeable != "MERGEABLE" || g.MergeState != "BEHIND" {
			t.Fatalf("#%d form: mergeable %q merge_state %q, want MERGEABLE BEHIND (the last computed, from the mark)", n, g.Mergeable, g.MergeState)
		}
	}
}

// Row (3): MERGEABLE -> CONFLICTING with nothing else moving: one marks call, no deep read, gh.mergeable CONFLICTING /
// DIRTY written from the mark (the review tables' "conflicts" stays right); the next round (unchanged) writes nothing
// and does not take the write for a seat's edit (no form-edit deep read). Then UNKNOWN: no write, no deep read, the
// form keeps CONFLICTING. RED on c4004255 (a deep read: 2 calls); RED if the read-only hash is not moved with the
// write (the next round reads deep for a "form-edit").
func TestD4BAConflictIsWrittenFromTheMarkAndUnknownIsNot(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	pr := gh.prs[c.Repos[0]][905200]
	k := ChildKey(c.Repos[0], 905200)
	pr.Mergeable, pr.MergeSt = "CONFLICTING", "DIRTY"
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 || keys(r) != k {
		t.Fatalf("conflict: %d calls, writes %q; want 2 (the search, the marks), %s", calls, keys(r), k)
	}
	var g GH
	if err := json.Unmarshal(gh.owned[k]["gh"], &g); err != nil {
		t.Fatal(err)
	}
	if g.Mergeable != "CONFLICTING" || g.MergeState != "DIRTY" {
		t.Fatalf("form after the conflict: %q %q, want CONFLICTING DIRTY", g.Mergeable, g.MergeState)
	}
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if calls != 2 || len(r.Forms) != 0 {
		t.Fatalf("unchanged after the write: %d calls, writes %q; want 2 (the search, the marks), none (the write is not a seat's edit)", calls, keys(r))
	}
	pr.Mergeable, pr.MergeSt = "UNKNOWN", "UNKNOWN"
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(3*HotEvery))
	if calls != 2 || len(r.Forms) != 0 {
		t.Fatalf("UNKNOWN: %d calls, writes %q; want 2 (the search, the marks), none", calls, keys(r))
	}
	if err := json.Unmarshal(gh.owned[k]["gh"], &g); err != nil || g.Mergeable != "CONFLICTING" {
		t.Fatalf("form after UNKNOWN: %q (%v), want CONFLICTING kept", g.Mergeable, err)
	}
}

// Row (4): the round log names its deep reads by reason, so a measured hour is attributable from the journal
// alone: the first round "first=2", an updatedAt move "mark:updated_at=1". Literal oracle. RED on c4004255 (no line).
func TestD4BTheRoundLogNamesDeepReasons(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if !strings.Contains(evLog(r), "deep reasons: first=2 (#71gg D4b)") {
		t.Fatalf("first round log: %s", evLog(r))
	}
	gh.prs[c.Repos[0]][905200].UpdatedAt = "2026-11-20T04:03:00Z"
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if !strings.Contains(evLog(r), "deep reasons: mark:updated_at=1 (#71gg D4b)") {
		t.Fatalf("updatedAt round log: %s", evLog(r))
	}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if strings.Contains(evLog(r), "deep reasons:") {
		t.Fatalf("a round with no deep read logs reasons: %s", evLog(r))
	}
}

// Row (3b): a PR first read while GitHub had not computed mergeability (UNKNOWN: its hourly backoff armed) whose
// mark then shows computed values is no longer stuck: no deep read for the next 70 min (rounds every 5 min), the
// values written from the mark. RED on c4004255 (the computed mark is read deep at 5 min); RED if a computed mark does
// not end the backoff (a deep read at 60 min).
func TestD4BAComputedMarkEndsTheUnknownBackoff(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][903800]
	pr.Mergeable, pr.MergeSt = "UNKNOWN", "UNKNOWN"
	r, _ := round(t, gh, State{}, c, ttl, t0)
	pr.Mergeable, pr.MergeSt = "MERGEABLE", "BLOCKED"
	var deepAt []time.Duration
	for at := HotEvery; at <= 70*time.Minute; at += HotEvery {
		before := len(gh.calls)
		r, _ = round(t, gh, r.State, c, ttl, t0.Add(at))
		if deepOf(gh.calls[before:], 903800) > 0 {
			deepAt = append(deepAt, at)
		}
	}
	if len(deepAt) != 0 {
		t.Fatalf("deep reads of the PR at %v, want none (computed from 5 min on)", deepAt)
	}
	var g GH
	if err := json.Unmarshal(gh.owned[ChildKey(c.Repos[0], 903800)]["gh"], &g); err != nil || g.Mergeable != "MERGEABLE" || g.MergeState != "BLOCKED" {
		t.Fatalf("form: %q %q (%v), want MERGEABLE BLOCKED", g.Mergeable, g.MergeState, err)
	}
}

// Review B1: the write from the mark is guarded like the deep write: Expect carries the gh the core read, so a
// seat's edit landed since (a label, a thread reply) refuses the write instead of being overwritten. RED on 3df74272
// (no Expect).
func TestD4BAMarkWriteExpectsTheFormItRead(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	k := ChildKey(c.Repos[0], 905200)
	read := append(json.RawMessage(nil), gh.owned[k]["gh"]...)
	gh.prs[c.Repos[0]][905200].Mergeable, gh.prs[c.Repos[0]][905200].MergeSt = "CONFLICTING", "DIRTY"
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if keys(r) != k {
		t.Fatalf("writes %q, want %s", keys(r), k)
	}
	if got := r.Forms[0].Expect["gh"]; !sameJSON(got, read) {
		t.Fatalf("the mark write expects gh %.80s, want the form as read (%.80s)", got, read)
	}
}

// Review B2: settled to settled, equal counts: the required "Rust PR" turns FAILURE while the optional "Lint" turns
// SUCCESS between looks; the rollup stays FAILURE, the counts stay {FAILURE 1, SUCCESS 1}, only merge_state moves
// (UNSTABLE -> BLOCKED). It is read deep once: the form's Rust PR is fail (merge_ready never shows it ready). RED on
// 3df74272 (no deep read: the form keeps Rust PR pass).
func TestD4BAnEqualCountCheckSwapIsReadOnce(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	key := ChildKey(c.Repos[0], d4PR)
	roll := pr.Commits.Nodes[0].Commit.Rollup
	if roll == nil {
		t.Fatal("fixture: no rollup")
	}
	set := func(rust, lint, mergeSt string) {
		roll.State = "FAILURE"
		roll.Contexts.Nodes = []Context{{Typename: "CheckRun", Name: "Rust PR", Status: "COMPLETED", Conclusion: rust},
			{Typename: "CheckRun", Name: "Lint", Status: "COMPLETED", Conclusion: lint}}
		roll.Contexts.TotalCount = 2
		roll.Contexts.Counts = runs("FAILURE", 1, "SUCCESS", 1)
		pr.Mergeable, pr.MergeSt = "MERGEABLE", mergeSt
	}
	set("SUCCESS", "FAILURE", "UNSTABLE")
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if s := formCheck(t, r, key, "Rust PR"); s != "pass" {
		t.Fatalf("first read: Rust PR %q, want pass", s)
	}
	set("FAILURE", "SUCCESS", "BLOCKED")
	before := len(gh.calls)
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if n := deepOf(gh.calls[before:], d4PR); n != 1 {
		t.Fatalf("equal-count swap: %d deep, want 1: log %s", n, evLog(r))
	}
	if s := formCheck(t, r, key, "Rust PR"); s != "fail" {
		t.Fatalf("after the swap: Rust PR %q, want fail", s)
	}
	before = len(gh.calls)
	round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if n := deepOf(gh.calls[before:], d4PR); n != 0 {
		t.Fatalf("unchanged after the read: %d deep, want 0", n)
	}
}

// Review B3: an epoch-due PR whose mergeable moves in the same round is written ONCE (its epoch deep read; no second
// write from the mark that the first would make stale). RED on 3df74272 (two writes for the form).
func TestD4BAnEpochReadAndAMarkMoveWriteTheFormOnce(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	k := ChildKey(c.Repos[0], 905200)
	r.State.Entities[k].Epoch = DeepEpoch - 1
	gh.prs[c.Repos[0]][905200].Mergeable, gh.prs[c.Repos[0]][905200].MergeSt = "CONFLICTING", "DIRTY"
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	n := 0
	for _, f := range r.Forms {
		if f.Key == k {
			n++
		}
	}
	if n != 1 || whys(r)[905200] != "epoch" {
		t.Fatalf("writes for %s: %d (whys %v), want 1 (the epoch read)", k, n, whys(r))
	}
}

// Review N1: a mark move on a held form the core could not read this round is not lost: nothing is written, the last
// known value does not move, and the round its form is read writes it. RED on 3df74272 (the move is taken as known
// and never written until the next deep read).
func TestD4BAMarkMoveOnAnUnreadFormIsWrittenOnceRead(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	k := ChildKey(c.Repos[0], 905200)
	kept := gh.owned[k]
	gh.owned[k] = map[string]json.RawMessage{} // the core could not read it this round
	gh.prs[c.Repos[0]][905200].Mergeable, gh.prs[c.Repos[0]][905200].MergeSt = "CONFLICTING", "DIRTY"
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if len(r.Forms) != 0 {
		t.Fatalf("unread form: writes %q, want none", keys(r))
	}
	gh.owned[k] = kept
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	var g GH
	if keys(r) != k || json.Unmarshal(r.Forms[0].Set["gh"], &g) != nil || g.Mergeable != "CONFLICTING" {
		t.Fatalf("read again: writes %q mergeable %q, want %s CONFLICTING", keys(r), g.Mergeable, k)
	}
}

// Review N2: a write-only round matches no rule, so it must not re-tier an issue of ours a rule names: the explicit
// rule's tier (hot) stays. RED on 3df74272 (the wake round re-tiers it warm).
func TestD4BAWriteOnlyRoundKeepsARuleNamedIssuesTier(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: []int{1}, ours: []int{500}, explicit: []int{500}, max: 10, ttl: 6 * time.Hour})
	w.run(t, d2Now, false)
	k := IssueKey(capRepo, 500)
	if e := w.st.Entities[k]; e == nil || e.Tier != "hot" {
		t.Fatalf("after a full round: %+v, want tier hot (its rule's)", e)
	}
	w.run(t, d2Now.Add(time.Minute), true)
	if e := w.st.Entities[k]; e == nil || e.Tier != "hot" {
		t.Fatalf("after a write-only round: %+v, want tier hot kept", e)
	}
}

// Review N3: a PR no longer open (held in its closed grace) gets no write from its mark: mergeable on a closed PR is
// not news. RED if mergeFromMark drops its OPEN check (a write).
func TestD4BAClosedPRGetsNoMarkWrite(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	pr := gh.prs[c.Repos[0]][905200]
	pr.State = "CLOSED"
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery)) // read deep: its state moved
	pr.Mergeable, pr.MergeSt = "CONFLICTING", "DIRTY"
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(ColdEvery+HotEvery))
	for _, f := range r.Forms {
		if f.Key == ChildKey(c.Repos[0], 905200) && !f.Retire {
			t.Fatalf("closed PR: a write %v, want none", f.Set)
		}
	}
}
