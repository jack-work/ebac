package ghcache

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// regAlarms is the round's register sync.alarm.<kind> map, or nil.
func regAlarms(r Result, kind string) map[string]any {
	al, _ := r.Register["alarm"].(map[string]any)
	m, _ := al[kind].(map[string]any)
	return m
}

// #124 incident replay (round 1754, 2026-12-02 11:18Z): a rule listed a PR
// among its issues; the marks read asked it as issue(number:) and GitHub
// answered 'Could not resolve to an Issue'. A listed number is asked
// as issueOrPullRequest and tracked as what it is: here a PR, written as one.
// RED before: it is dropped as a missing issue and nothing is written for it.
func TestAPRNumberListedAmongARulesIssuesIsTrackedAsAPR(t *testing.T) {
	gh := exampleWorld(t)
	c, ttl := cfg(t, `{"repos":["example/repo"],"rules":[{"repo":"example/repo","issues":[41]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	log := strings.Join(r.Log, "\n")
	e := r.State.Entities["repo-pr-41"]
	if e == nil || e.Kind != "" {
		t.Fatalf("repo-pr-41: %+v, want a PR entity; log:\n%s", e, log)
	}
	if _, ok := r.State.Entities["repo-issue-41"]; ok {
		t.Fatal("the listed number is still tracked as an issue")
	}
	if !strings.Contains(keys(r), "repo-pr-41") {
		t.Fatalf("writes %q, want repo-pr-41", keys(r))
	}
	if want := "repo-issue-41: rules[0] lists #41 as the other kind"; !strings.Contains(log, want) {
		t.Fatalf("log lacks %q:\n%s", want, log)
	}
	// The next round keeps it the PR it is: the rule's number maps to the PR
	// entity, so nothing is new and nothing is due a minute later (no marks
	// call, no second resolve). RED if the rule makes a fresh issue entity
	// again each round (one marks call a round to resolve it back).
	r2, calls := round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	if _, ok := r2.State.Entities["repo-issue-41"]; ok || r2.State.Entities["repo-pr-41"] == nil {
		t.Fatalf("round 2 entities: %v", entKeys(r2.State))
	}
	if calls != 0 || strings.Contains(strings.Join(r2.Log, "\n"), "as the other kind") {
		t.Fatalf("round 2: %d GraphQL call(s) (want 0), log %q", calls, r2.Log)
	}
}

// A listed number GitHub has no issue or PR for is dropped, named on the
// register (sync.alarm.unresolved.<key>), and the round goes on: the other
// listed number is written. RED before: no alarm names it.
func TestANonexistentListedNumberIsNamedAndTheRoundGoesOn(t *testing.T) {
	gh := exampleWorld(t)
	c, ttl := cfg(t, `{"repos":["example/repo"],"rules":[{"repo":"example/repo","issues":[999],"prs":[42]}]}`)
	r, err := Run(t.Context(), gh, State{}, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0})
	if err != nil {
		t.Fatalf("the round failed: %v", err)
	}
	if !strings.Contains(keys(r), "repo-pr-42") {
		t.Fatalf("writes %q, want repo-pr-42", keys(r))
	}
	al := regAlarms(r, AlarmUnresolved)
	got, _ := al["repo-issue-999"].(map[string]any)
	if got == nil || got["rule"] != 0 {
		t.Fatalf("alarm %v, want unresolved.repo-issue-999 with rule 0", al)
	}
	if len(al) != 1 {
		t.Fatalf("alarms %v, want only the unresolved number", al)
	}
	if _, ok := r.State.Entities["repo-issue-999"]; ok {
		t.Fatal("the unresolved number is still tracked")
	}
}

// exampleWorld is world(t)'s PRs copied into example/repo as #41 and #42.
func exampleWorld(t *testing.T) *fakeGH {
	t.Helper()
	gh := world(t)
	src := gh.prs[firstRepo(gh)]
	var a, b PR
	for _, pr := range src {
		if a.Number == 0 {
			a = *pr
		} else if b.Number == 0 {
			b = *pr
		}
	}
	a.Number, b.Number = 41, 42
	gh.prs["example/repo"] = map[int]*PR{41: &a, 42: &b}
	return gh
}

func firstRepo(gh *fakeGH) string {
	for repo := range gh.prs {
		return repo
	}
	return ""
}

func entKeys(st State) []string {
	var ks []string
	for k := range st.Entities {
		ks = append(ks, k)
	}
	return ks
}

// #124 review N2: a tracked PR with a form that stops resolving is kept
// through NotFoundAfter-1 NOT_FOUNDs in a row (a transient NOT_FOUND must not
// retire a form, which may carry praxis minted once), and dropped with its
// form retired on the third. RED before: dropped and retired on the first.
func TestATrackedPRNotFoundIsKeptTwiceThenRetired(t *testing.T) {
	gh := exampleWorld(t)
	c, ttl := cfg(t, `{"repos":["example/repo"],"rules":[{"repo":"example/repo","prs":[42]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if keys(r) != "repo-pr-42" {
		t.Fatalf("first round writes %q", keys(r))
	}
	delete(gh.prs["example/repo"], 42)
	for i := 1; i < NotFoundAfter; i++ {
		r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Duration(i)*ColdEvery))
		want := fmt.Sprintf("repo-pr-42: not found (%d of 3 in a row): kept", i)
		if strings.Contains(keys(r), "retire:") || r.State.Entities["repo-pr-42"] == nil || !strings.Contains(strings.Join(r.Log, "\n"), want) {
			t.Fatalf("NOT_FOUND %d: writes %q, log %q", i, keys(r), r.Log)
		}
	}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Duration(NotFoundAfter)*ColdEvery))
	if keys(r) != "retire:repo-pr-42" || r.State.Entities["repo-pr-42"] != nil {
		t.Fatalf("third NOT_FOUND: writes %q, entity %+v", keys(r), r.State.Entities["repo-pr-42"])
	}
}

// One NOT_FOUND then an answer resets the streak: two more NOT_FOUNDs keep it.
func TestANotFoundStreakResetsOnAnAnswer(t *testing.T) {
	gh := exampleWorld(t)
	c, ttl := cfg(t, `{"repos":["example/repo"],"rules":[{"repo":"example/repo","prs":[42]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	pr := gh.prs["example/repo"][42]
	delete(gh.prs["example/repo"], 42)
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(ColdEvery))
	gh.prs["example/repo"][42] = pr
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(2*ColdEvery))
	if e := r.State.Entities["repo-pr-42"]; e == nil || e.NotFound != 0 {
		t.Fatalf("after an answer: %+v, want not_found 0", e)
	}
	delete(gh.prs["example/repo"], 42)
	for i := 3; i <= 4; i++ {
		r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Duration(i)*ColdEvery))
	}
	if r.State.Entities["repo-pr-42"] == nil || strings.Contains(keys(r), "retire:") {
		t.Fatalf("two NOT_FOUNDs after a reset retired it: writes %q", keys(r))
	}
}
