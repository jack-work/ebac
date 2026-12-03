package ghcache

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// #71gg (12-01, 10:16 PM ET): at max 100 the cache was full again (58 issues
// of ours + 39 PRs) and five open PRs of ours stayed untracked, because an
// open issue of ours never yields its slot. At the cap a fresh PR of ours
// (an author search for Pass.Ours found it) now retires the issue of ours
// idle the longest with nothing open on it; the issue waits in
// State.IdleIssues with its form's praxis and comes back, praxis byte for
// byte, when its mark moves. Fixtures are synthetic (acme/widget, ids by
// number).

const evOurs = "our-author"

// evPraxis is issue n's praxis keys: distinct per issue, so a restore that
// took another issue's praxis is seen.
func evPraxis(n int) string {
	return fmt.Sprintf(`{"topic":"Effort ledger","k":0,"n":1,"summary":"outcome %d","delivers":"the ledger is live","status":"in-progress"}`, n)
}

// evWorld: 5 held PRs, 4 issues of ours (#500-#503), 2 fresh PRs (#200,
// #201), max 10: room 1, so one fresh PR needs a slot. The issues were last read deep 10, 30, 20 and 5 hours ago: #501 is
// the longest idle, then #502.
func evWorld(t *testing.T, now time.Time, ours string, explicit ...int) *capWorld {
	t.Helper()
	w := newCapWorld(t, capCase{live: seq(1, 5), fresh: seq(200, 2), ours: seq(500, 4), explicit: explicit, max: 10, ttl: 6 * time.Hour}, now)
	w.ours = ours
	fg := w.gh.fakeGH
	fg.issues = map[string]map[int]*Issue{capRepo: {}}
	w.owned = map[string]map[string]json.RawMessage{}
	for n, ago := range map[int]time.Duration{500: 10 * time.Hour, 501: 30 * time.Hour, 502: 20 * time.Hour, 503: 5 * time.Hour} {
		is := synthIssue(n, evOurs, "b")
		fg.issues[capRepo][n] = is
		k := IssueKey(capRepo, n)
		e := w.st.Entities[k]
		e.DeepAt = now.Add(-ago)
		e.Mark = Mark{UpdatedAt: is.UpdatedAt, State: "OPEN"}
		e.PraxisSeen, e.Render = hash12(evPraxis(n)), RenderEpoch // judged long ago, as live
		w.owned[k] = map[string]json.RawMessage{"praxis": json.RawMessage(evPraxis(n))}
	}
	return w
}

func evTracked(w *capWorld, n int) bool { _, ok := w.kids[ChildKey(capRepo, n)]; return ok }

func evLog(r Result) string { return strings.Join(r.Log, "\n") }

// RED if a PR of ours left out by the cap does not take the longest-idle
// clean issue of ours' slot, or another issue is retired.
func TestAtTheCapAPROfOursRetiresTheLongestIdleIssueOfOurs(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	r := w.run(t, now, false)
	if got := retires(r); !slices.Equal(got, []string{IssueKey(capRepo, 501)}) {
		t.Fatalf("retires %v, want only %s (the longest idle): log %s", got, IssueKey(capRepo, 501), evLog(r))
	}
	if !evTracked(w, 200) || !evTracked(w, 201) {
		t.Fatalf("PRs of ours #200 tracked %v, #201 tracked %v: want both", evTracked(w, 200), evTracked(w, 201))
	}
	ii := w.st.IdleIssues[IssueKey(capRepo, 501)]
	if ii == nil || ii.Entity == nil {
		t.Fatalf("idle record %+v, want #501's index line and no praxis copy (#71gg D1: its form keeps it)", ii)
	}
	for _, f := range r.Forms {
		if f.Key == IssueKey(capRepo, 501) && f.Retire && !f.Keep {
			t.Fatalf("#501 retired without keep: its archived form (and praxis) would lapse untracked")
		}
	}
	if _, still := w.st.OurIssues[IssueKey(capRepo, 501)]; still {
		t.Fatalf("#501 is still in OurIssues: it would be re-enrolled next round")
	}
}

// RED if an issue with anything open on it is retired: each row puts one
// open thing on the longest-idle issue (#501); the next idle (#502) goes.
func TestAnIssueOfOursWithAnythingOpenIsNeverRetired(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	k501 := IssueKey(capRepo, 501)
	for name, open := range map[string]func(w *capWorld){
		"pending write": func(w *capWorld) { // the form asks for a label GitHub does not have
			w.st.Entities[k501].Base = &Base{Labels: []string{}}
			w.owned[k501]["gh"] = json.RawMessage(`{"kind":"issue","number":501,"state":"OPEN","labels":["x"]}`)
			w.gh.fakeGH.wr = &fakeWrites{repoLabels: map[string]bool{"x": true}}
		},
		"redo": func(w *capWorld) { w.st.Entities[k501].Redo = true },
		"alarm": func(w *capWorld) {
			w.st.Entities[k501].Alarms = map[string]Alarm{"conflict.body": {At: "t", Detail: "d"}}
		},
		"over-bound": func(w *capWorld) { w.st.Entities[k501].Over = map[string]*OverEpisode{"state": {}} },
		"praxis edited, not yet rendered": func(w *capWorld) { // review B2
			w.owned[k501]["praxis"] = json.RawMessage(evPraxis(9001))
		},
		"moved this round": func(w *capWorld) { // review I1: its mark is read and moved
			w.st.Entities[k501].MarkAt = now.Add(-48 * time.Hour)
			w.gh.fakeGH.issues[capRepo][501].UpdatedAt = "2026-12-02T02:59:00Z"
		},
		"back from idle, praxis not yet written": func(w *capWorld) { // review r2 B2
			w.st.IdleIssues = map[string]*IdleIssue{k501: {Ref: Ref{Repo: capRepo, N: 501, Issue: true}, Entity: &Entity{Kind: KindIssue, Repo: capRepo, N: 501}, Back: true}}
		},
		"want": func(w *capWorld) {
			w.owned[k501]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := evWorld(t, now, evOurs)
			open(w)
			r := w.run(t, now, false)
			if got := retires(r); !slices.Equal(got, []string{IssueKey(capRepo, 502)}) {
				t.Fatalf("retires %v, want only %s (#501 has something open): log %s", got, IssueKey(capRepo, 502), evLog(r))
			}
		})
	}
}

// #71gg D2: a PR NOT of ours (tier 5) outranks an idle issue of ours (tier
// 6): both fresh PRs are tracked and the longest-idle clean issue (#501) is
// archived for the one with no free slot. RED on 21f5458c: one PR waited and
// nothing was archived.
func TestAPRNotOfOursTakesAnIdleIssuesSlot(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, "someone-else")
	r := w.run(t, now, false)
	if got := retires(r); !slices.Equal(got, []string{IssueKey(capRepo, 501)}) {
		t.Fatalf("retires %v, want only %s (the longest-idle issue of ours): log %s", got, IssueKey(capRepo, 501), evLog(r))
	}
	if !evTracked(w, 200) || !evTracked(w, 201) {
		t.Fatalf("#200 tracked %v, #201 tracked %v: want both", evTracked(w, 200), evTracked(w, 201))
	}
}

// #71gg D2 overflow: every issue of ours has work open (fixed) and the held
// PRs are ours (tier 1, fixed): the one fresh PR of ours with no slot is
// never admitted past the cap and never dropped silently: it is logged and
// the register carries AlarmCapOurs naming it.
func TestWithNoSlotThePROfOursWaitsWithANamedAlarm(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	for _, n := range seq(500, 4) {
		w.st.Entities[IssueKey(capRepo, n)].Redo = true
	}
	r := w.run(t, now, false)
	if got := retires(r); len(got) != 0 {
		t.Fatalf("retires %v, want none", got)
	}
	if !evTracked(w, 201) || evTracked(w, 200) {
		t.Fatalf("#200 tracked %v, #201 tracked %v: want #201 (newer number) in, #200 out", evTracked(w, 200), evTracked(w, 201))
	}
	k := ChildKey(capRepo, 200)
	if !strings.Contains(evLog(r), "cap 10 forms: 1 open PR(s) of ours wait: the PRs of ours and the forms with work open fill the cap: "+k) {
		t.Fatalf("log does not name %s: %s", k, evLog(r))
	}
	al, _ := w.reg["alarm"].(map[string]any)
	co, _ := al[AlarmCapOurs].(map[string]any)
	if len(co) != 1 || co[k] == nil {
		t.Fatalf("cap-ours alarm %v, want exactly one naming %s", al[AlarmCapOurs], k)
	}
}

// RED if an issue of ours an explicit rule also names is retired: the rule
// would re-create it bare next round, its praxis not restored (review I4).
func TestAnIssueOfOursAnExplicitRuleNamesIsNotRetired(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs, 501)
	r := w.run(t, now, false)
	if got := retires(r); !slices.Equal(got, []string{IssueKey(capRepo, 502)}) {
		t.Fatalf("retires %v, want only %s (#501 is named by a rule): log %s", got, IssueKey(capRepo, 502), evLog(r))
	}
}
