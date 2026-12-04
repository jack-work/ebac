package ghcache

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// #71gg D2 (12-03, the live cap: 59 issues of ours + 41 PRs = 100, five new
// PRs untracked): the cap admits in ONE ranked order (admit.go). Each row
// below is RED on 21f5458c (D1) and names what it pins. Fixtures are
// synthetic (acme/widget, ids by number); a PR's author is our-author, ours
// when Pass.Ours is evOurs.

var d2Now = time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)

// d2World: held PRs live, fresh PRs fresh, idle issues of ours (#500 up,
// read deep 10, 30, 20, 5, ... hours ago, praxis rendered: archivable),
// max forms.
func d2World(t *testing.T, ours string, cc capCase) *capWorld {
	t.Helper()
	w := newCapWorld(t, cc, d2Now)
	w.ours = ours
	fg := w.gh.fakeGH
	fg.issues = map[string]map[int]*Issue{capRepo: {}}
	w.owned = map[string]map[string]json.RawMessage{}
	ago := []time.Duration{10 * time.Hour, 30 * time.Hour, 20 * time.Hour, 5 * time.Hour}
	for i, n := range cc.ours {
		is := synthIssue(n, evOurs, "b")
		fg.issues[capRepo][n] = is
		k := IssueKey(capRepo, n)
		e := w.st.Entities[k]
		e.DeepAt = d2Now.Add(-ago[i%len(ago)] - time.Duration(i/len(ago))*time.Minute)
		e.Mark = Mark{UpdatedAt: is.UpdatedAt, State: "OPEN"}
		e.PraxisSeen, e.Render = hash12(evPraxis(n)), RenderEpoch
		w.owned[k] = map[string]json.RawMessage{"praxis": json.RawMessage(evPraxis(n))}
	}
	return w
}

// D2 order: a cap full of issues of ours (one PR of ours held), a new PR of
// ours: it is admitted, the one that leaves is the longest-idle issue (tier
// 6), and the held PR of ours (tier 1) stays.
func TestD2ANewPROfOursTakesTheLongestIdleIssuesSlot(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: []int{1}, fresh: []int{200}, ours: seq(500, 4), max: 5, ttl: 6 * time.Hour})
	r := w.run(t, d2Now, false)
	if got := retires(r); !slices.Equal(got, []string{IssueKey(capRepo, 501)}) {
		t.Fatalf("retires %v, want only %s (idle 30 h): log %s", got, IssueKey(capRepo, 501), evLog(r))
	}
	if !held(w, 200) || !held(w, 1) {
		t.Fatalf("#200 held %v, #1 held %v: want both", held(w, 200), held(w, 1))
	}
}

// D2 overflow: tier 1 alone exceeds the cap. No PR of ours is ever cut to
// make room (the 5 held stay), the new one is not admitted past the cap, and
// it is named twice: the log and AlarmCapOurs on the register.
func TestD2PRsOfOursOverTheCapAlarmNamedNeverCut(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: seq(1, 5), fresh: []int{200}, max: 5, ttl: 6 * time.Hour})
	w.gh.fakeGH.prs[capRepo][200].UpdatedAt = "2026-12-03T17:00:00Z" // the newest activity: it still never displaces a PR of ours
	r := w.run(t, d2Now, false)
	if got := retires(r); len(got) != 0 {
		t.Fatalf("retires %v: a PR of ours was cut", got)
	}
	if held(w, 200) || len(w.kids) != 5 {
		t.Fatalf("#200 held %v, %d forms: want #200 out, 5 forms", held(w, 200), len(w.kids))
	}
	k := ChildKey(capRepo, 200)
	if !strings.Contains(evLog(r), "1 open PR(s) of ours wait") || !strings.Contains(evLog(r), k) {
		t.Fatalf("log does not name %s: %s", k, evLog(r))
	}
	al, _ := w.reg["alarm"].(map[string]any)
	co, _ := al[AlarmCapOurs].(map[string]any)
	if len(co) != 1 || co[k] == nil {
		t.Fatalf("cap-ours alarm %v, want one naming %s", al[AlarmCapOurs], k)
	}
}

// The ruling (12-03): a waiting create outranks a draft PR of
// ours. The cap is full (3 PRs of ours, one a draft; an issue of ours with
// work open): the draft is parked (back when it moves) and the create mints
// this round. The same world with no draft: no PR of ours leaves, the create
// waits.
func TestD2AWaitingCreateOutranksADraftPROfOurs(t *testing.T) {
	for _, draft := range []bool{true, false} {
		t.Run(fmt.Sprintf("draft=%v", draft), func(t *testing.T) {
			w := d2World(t, "", capCase{live: seq(1, 3), ours: []int{500}, creates: 1, max: 4, ttl: 6 * time.Hour})
			// The PRs are ours: authored by Pass.Ours ("ours", the login the create's listing asks for).
			fg := w.gh.fakeGH
			for _, n := range seq(1, 3) {
				fg.prs[capRepo][n] = synthPR(t, n, "ours", nil, n == 3 && draft, 0)
			}
			fg.search["repo:"+capRepo+" is:pr is:open author:ours"] = seq(1, 3)
			delete(fg.search, "repo:"+capRepo+" is:pr is:open author:our-author")
			w.cfg.Rules[0].Author = []string{"ours"}
			w.st.Entities[IssueKey(capRepo, 500)].Redo = true // work open: it stays
			r := w.run(t, d2Now, false)
			got := retires(r)
			if !draft {
				if len(got) != 0 || len(w.cg.mutations) != 0 {
					t.Fatalf("retires %v, creates posted %d: want none (no draft to yield)", got, len(w.cg.mutations))
				}
				return
			}
			if !slices.Equal(got, []string{ChildKey(capRepo, 3)}) {
				t.Fatalf("retires %v, want only the draft %s: log %s", got, ChildKey(capRepo, 3), evLog(r))
			}
			if _, parked := w.st.Idle[ChildKey(capRepo, 3)]; !parked {
				t.Fatalf("the draft is not parked in State.Idle: it would not come back when it moves")
			}
			if len(w.cg.mutations) != 1 {
				t.Fatalf("creates posted %d, want 1 this round: log %s", len(w.cg.mutations), evLog(r))
			}
		})
	}
}

// Open work never leaves: a waiting create at a full cap of PRs not ours.
// The one that would go first (#1, lowest number at the same activity) has a
// redo open, so #2 goes; #1 stays.
func TestD2APROfOthersWithWorkOpenIsNeverParked(t *testing.T) {
	w := d2World(t, "someone-else", capCase{live: seq(1, 4), creates: 1, max: 4, ttl: 6 * time.Hour})
	w.st.Entities[ChildKey(capRepo, 1)].Redo = true
	r := w.run(t, d2Now, false)
	if got := retires(r); !slices.Equal(got, []string{ChildKey(capRepo, 2)}) {
		t.Fatalf("retires %v, want only %s (#1 has a redo open): log %s", got, ChildKey(capRepo, 2), evLog(r))
	}
	if !held(w, 1) {
		t.Fatal("#1 (work open) left")
	}
}

// Tier 5 order (an author rule's PRs first): one free slot, two new PRs not
// ours: #300, held by a label only and active later, and #200, held by the
// author rule. #200 is admitted, #300 waits, named.
func TestD2AnAuthorRulePROutranksATagPRInTier5(t *testing.T) {
	w := d2World(t, "someone-else", capCase{live: seq(1, 3), fresh: []int{200}, max: 4, ttl: 6 * time.Hour})
	fg := w.gh.fakeGH
	tag := synthPR(t, 300, "tagger", []string{"keep"}, false, 0)
	tag.UpdatedAt = "2026-12-03T17:00:00Z" // newer than #200 (2026-11-20)
	fg.prs[capRepo][300] = tag
	fg.search["repo:"+capRepo+` is:pr is:open label:"keep"`] = []int{300}
	w.cfg.Rules = append(w.cfg.Rules, Rule{Repo: capRepo, Label: []string{"keep"}})
	r := w.run(t, d2Now, false)
	if !held(w, 200) || held(w, 300) {
		t.Fatalf("#200 held %v, #300 held %v: want the author-rule PR in, the label PR out: log %s", held(w, 200), held(w, 300), evLog(r))
	}
	if !strings.Contains(evLog(r), "1 PR(s) not tracked: "+ChildKey(capRepo, 300)) {
		t.Fatalf("#300 not named: %s", evLog(r))
	}
}

// No thrash: a PR a label holds, parked at the cap for an explicit number,
// is not parked again while it does not move: back as a candidate, it loses
// to the held forms of its activity (on 21f5458c a label-held PR never
// yielded: the explicit number waited).
func TestD2AParkedLabelPRStaysOutUntilItMoves(t *testing.T) {
	w := idleWorld(t, capCase{live: seq(1, 4), labeled: seq(1, 4), explicit: []int{2000}, max: 4, ttl: 6 * time.Hour})
	r := w.run(t, idleNow, false)
	if got := retires(r); !slices.Equal(got, []string{ChildKey(capRepo, 1)}) {
		t.Fatalf("round 1 retires %v, want only %s: log %s", got, ChildKey(capRepo, 1), evLog(r))
	}
	for i := 1; i <= 2; i++ {
		r = w.run(t, idleNow.Add(time.Duration(i)*time.Hour), false)
		if got := retires(r); len(got) != 0 || held(w, 1) {
			t.Fatalf("round %d: retires %v, #1 held %v: want nothing (unmoved): log %s", i+1, got, held(w, 1), evLog(r))
		}
	}
}

// The idle budget: with MaxIdleIssues records already archived no issue of
// ours is archived (the cap never counts a slot it cannot free): the new PR
// of ours waits, named, and the reply holds at most max forms (run checks).
func TestD2PastTheIdleBudgetNoIssueIsArchived(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: []int{1}, fresh: []int{200}, ours: seq(500, 4), max: 5, ttl: 6 * time.Hour})
	w.st.IdleIssues = map[string]*IdleIssue{}
	for i := range MaxIdleIssues {
		n := 9000 + i
		is := synthIssue(n, evOurs, "b") // idle, unmoved since archived
		w.gh.fakeGH.issues[capRepo][n] = is
		w.st.IdleIssues[IssueKey(capRepo, n)] = &IdleIssue{Ref: Ref{Repo: capRepo, N: n, Issue: true}, UpdatedAt: is.UpdatedAt, At: d2Now,
			Entity: &Entity{Kind: KindIssue, Repo: capRepo, N: n}}
	}
	r := w.run(t, d2Now, false)
	if got := retires(r); len(got) != 0 {
		t.Fatalf("retires %v past the idle budget, want none: log %s", got, evLog(r))
	}
	if held(w, 200) || !strings.Contains(evLog(r), "open PR(s) of ours wait") {
		t.Fatalf("#200 held %v: want it waiting, named: log %s", held(w, 200), evLog(r))
	}
}

// Review r1 B1: the cap runs before step 4b, so a seat's edit on a form is not yet a redo. A draft PR of ours whose
// form asks for a PR body write (prbody.enrolled) or carries a merge citation not yet taken in is never parked for
// a waiting create: the edit would leave with the form. RED on 5a0337a: the draft was parked.
func TestD2ADraftWithASeatEditOnItsFormIsNeverParked(t *testing.T) {
	for name, edit := range map[string]json.RawMessage{
		"prbody enrolled": json.RawMessage(`{"enrolled":true}`),
		"merge citation":  json.RawMessage(`{"main_red":"run 1: failed on main too"}`),
	} {
		t.Run(name, func(t *testing.T) {
			w := d2World(t, "", capCase{live: seq(1, 3), ours: []int{500}, creates: 1, max: 4, ttl: 6 * time.Hour})
			fg := w.gh.fakeGH
			for _, n := range seq(1, 3) {
				fg.prs[capRepo][n] = synthPR(t, n, "ours", nil, n == 3, 0)
			}
			fg.search["repo:"+capRepo+" is:pr is:open author:ours"] = seq(1, 3)
			delete(fg.search, "repo:"+capRepo+" is:pr is:open author:our-author")
			w.cfg.Rules[0].Author = []string{"ours"}
			w.st.Entities[IssueKey(capRepo, 500)].Redo = true
			key := "prbody"
			if name == "merge citation" {
				key = "merge"
			}
			w.owned[ChildKey(capRepo, 3)] = map[string]json.RawMessage{key: edit}
			w.schemas = map[string]json.RawMessage{capRepo: pbSchema(t)} // an enrollment asks a body write only where a schema renders it (#162)
			r := w.run(t, d2Now, false)
			if got := retires(r); len(got) != 0 {
				t.Fatalf("retires %v: the draft left with a seat's edit on its form: log %s", got, evLog(r))
			}
			if !held(w, 3) {
				t.Fatal("the draft is not held")
			}
		})
	}
}

// Review r1 B1 (N2): a held PR whose form the core could not read this round is never parked: what is open on it is
// not known. RED on 5a0337a: an unread form counted as idle.
func TestD2APRWhoseFormWasNotReadIsNeverParked(t *testing.T) {
	w := d2World(t, "someone-else", capCase{live: seq(1, 4), creates: 1, max: 4, ttl: 6 * time.Hour})
	w.unread = map[string]bool{ChildKey(capRepo, 1): true}
	r := w.run(t, d2Now, false)
	if got := retires(r); !slices.Equal(got, []string{ChildKey(capRepo, 2)}) {
		t.Fatalf("retires %v, want only %s (#1's form was not read): log %s", got, ChildKey(capRepo, 2), evLog(r))
	}
}

// Review r1 B2: a PR of ours an explicit rule also lists is tier 1, not tier 2 (ruling 12-03: tier 1 = open non-draft
// PRs of ours). One free slot, two new PRs of ours: #201 listed (older), #200 unlisted (newer): the newer one is
// admitted, and the one left out is named in the cap-ours alarm, not the explicit-waiting one. RED on 5a0337a.
func TestD2AListedPROfOursIsTier1(t *testing.T) {
	w := d2World(t, evOurs, capCase{live: seq(1, 3), fresh: []int{200, 201}, explicitPRs: []int{201}, max: 4, ttl: 6 * time.Hour})
	w.gh.fakeGH.prs[capRepo][200].UpdatedAt = "2026-12-03T17:00:00Z"
	r := w.run(t, d2Now, false)
	if !held(w, 200) || held(w, 201) {
		t.Fatalf("#200 held %v, #201 held %v: want the newer #200 in: log %s", held(w, 200), held(w, 201), evLog(r))
	}
	al, _ := w.reg["alarm"].(map[string]any)
	co, _ := al[AlarmCapOurs].(map[string]any)
	if co[ChildKey(capRepo, 201)] == nil || al[AlarmExplicitWaiting] != nil {
		t.Fatalf("alarms %v: want cap-ours naming %s and no explicit-waiting", al, ChildKey(capRepo, 201))
	}
}
