package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// #71gg D4 (#107): a mark move of CHECK fields only (the checks digest, the rollup, merge_state) costs no deep read
// while CI runs; the PR is read deep ONCE when CI settles (no PENDING/QUEUED/IN_PROGRESS/WAITING/EXPECTED/REQUESTED
// count), and at most hourly while it never settles (ChecksStuckEvery, named in the round log). A FORM field move
// (head, updatedAt, state, draft) is read deep as before (#71gg D4b: mergeable / merge_state follow the mark). The planner's ruling (12-03): settle-once,
// because merge readiness reads per-name gh.checks that only a deep read has.

const d4PR = 905200

// d4Run sets the fixture PR's checks: one named CheckRun "Rust PR" in the given status/conclusion, and the counts.
func d4Run(t *testing.T, pr *PR, status, conclusion string, counts Counts, rollup string) {
	t.Helper()
	roll := pr.Commits.Nodes[0].Commit.Rollup
	if roll == nil {
		t.Fatal("fixture: no rollup")
	}
	roll.State = rollup
	roll.Contexts.Nodes = []Context{{Typename: "CheckRun", Name: "Rust PR", Status: status, Conclusion: conclusion}}
	roll.Contexts.TotalCount = 1
	roll.Contexts.Counts = counts
}

func runs(kv ...any) Counts {
	var c Counts
	for i := 0; i+1 < len(kv); i += 2 {
		c.Runs = append(c.Runs, StateCount{kv[i].(string), kv[i+1].(int)})
	}
	return c
}

// deepOf counts the deep reads of PR n in calls.
func deepOf(calls []string, n int) int {
	k := 0
	for _, q := range calls {
		if strings.Contains(q, fmt.Sprintf("p%d: pullRequest(number:%d){...D}", n, n)) {
			k++
		}
	}
	return k
}

func formCheck(t *testing.T, r Result, key, name string) string {
	t.Helper()
	for _, f := range r.Forms {
		if f.Key != key {
			continue
		}
		var g GH
		if err := json.Unmarshal(f.Set["gh"], &g); err != nil {
			t.Fatal(err)
		}
		if c := g.Checks[name]; c != nil {
			return c.State
		}
		return "absent"
	}
	return "no write"
}

// mergeWith is merge_ready (merge.go) over a PR every other rule passes, its required pipeline "Rust PR" at the
// state the cache's form carries: the form's per-name check is what decides it.
func mergeWith(t *testing.T, rust string) *MergeReady {
	t.Helper()
	g := readyGH()
	g.Checks["Rust PR"] = &Check{State: rust}
	m := mergeCase{g: g}.run(t)
	if m == nil {
		t.Fatal("merge_ready: nil")
	}
	return m
}

// Row "D4 checks-only": CI running, the counts move (one more check done, still IN_PROGRESS ones left): the round
// costs the marks call only, no deep read, no form write. RED on the old trigger (any mark move reads deep).
func TestD4ChecksChurnCostsNoDeepRead(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	d4Run(t, pr, "IN_PROGRESS", "", runs("IN_PROGRESS", 3, "SUCCESS", 2), "PENDING")
	r, _ := round(t, gh, State{}, c, ttl, t0)
	pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts = runs("IN_PROGRESS", 2, "SUCCESS", 3)
	before := len(gh.calls)
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 || deepOf(gh.calls[before:], d4PR) != 0 || len(r.Forms) != 0 {
		t.Fatalf("churn: %d calls, %d deep, writes %q; want 2 (the search, the marks), 0, none", calls, deepOf(gh.calls[before:], d4PR), keys(r))
	}
	// the rollup turning FAILURE while checks still run is churn too (it settles later)
	pr.Commits.Nodes[0].Commit.Rollup.State = "FAILURE"
	pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts = runs("IN_PROGRESS", 1, "FAILURE", 1, "SUCCESS", 3)
	before = len(gh.calls)
	_, calls = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if calls != 2 || deepOf(gh.calls[before:], d4PR) != 0 {
		t.Fatalf("rollup FAILURE mid-run: %d calls, %d deep; want 2 (the search, the marks), 0", calls, deepOf(gh.calls[before:], d4PR))
	}
}

// Planner row (1): a required check pending -> churn -> settles green: exactly ONE deep read over the run, at the
// settle, and the form's gh.checks["Rust PR"] goes pending -> pass (what merge_ready reads: TestMergeReadyNamesEachMissingPart
// "ready" vs "a pending pipeline"). RED on the old trigger (a deep read at the churn too: 2) and RED if a CHECK-only
// move never reads deep (the check stays pending: merge_ready never true).
func TestD4ARequiredCheckSettlingGreenIsReadOnce(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	key := ChildKey(c.Repos[0], d4PR)
	d4Run(t, pr, "IN_PROGRESS", "", runs("IN_PROGRESS", 2, "SUCCESS", 3), "PENDING")
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if s := formCheck(t, r, key, "Rust PR"); s != "pending" {
		t.Fatalf("first read: Rust PR %q, want pending", s)
	}
	if m := mergeWith(t, formCheck(t, r, key, "Rust PR")); m.Ready {
		t.Fatalf("merge_ready with Rust PR pending: %+v", m)
	}
	start := len(gh.calls)
	pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts = runs("IN_PROGRESS", 1, "SUCCESS", 4)
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	d4Run(t, pr, "COMPLETED", "SUCCESS", runs("SUCCESS", 5), "SUCCESS")
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if n := deepOf(gh.calls[start:], d4PR); n != 1 {
		t.Fatalf("deep reads over churn + settle: %d, want 1", n)
	}
	if s := formCheck(t, r, key, "Rust PR"); s != "pass" {
		t.Fatalf("after the settle: Rust PR %q, want pass", s)
	}
	if m := mergeWith(t, formCheck(t, r, key, "Rust PR")); !m.Ready {
		t.Fatalf("merge_ready after the settle: %+v, want ready", m)
	}
	why := ""
	for _, d := range r.Telemetry.Deep {
		if d.PR == d4PR {
			why = d.Why
		}
	}
	if why != "checks-settled" {
		t.Fatalf("deep why %q, want checks-settled", why)
	}
	// settled and unchanged: nothing more
	before := len(gh.calls)
	if _, calls := round(t, gh, r.State, c, ttl, t0.Add(3*HotEvery)); calls != 2 || deepOf(gh.calls[before:], d4PR) != 0 { // the search + the marks
		t.Fatalf("settled, unchanged: %d calls", calls)
	}
}

// Row "D4 form change": with CI running, a FORM field move is read deep exactly once, each field alone.
// RED if a FORM field is treated as a CHECK field (no deep read) or read twice. (#71gg D4b: mergeable is no longer
// a FORM field: TestD4BAConflictIsWrittenFromTheMarkAndUnknownIsNot.)
func TestD4AFormFieldMoveIsReadOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		move func(pr *PR)
	}{
		{"updatedAt", func(pr *PR) { pr.UpdatedAt = "2026-11-20T04:03:00Z" }},
		{"state", func(pr *PR) { pr.State = "CLOSED" }},
		{"draft", func(pr *PR) { pr.Draft = !pr.Draft }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := world(t)
			c, ttl := cfg(t, hotAuthor)
			pr := gh.prs[c.Repos[0]][d4PR]
			d4Run(t, pr, "IN_PROGRESS", "", runs("IN_PROGRESS", 2, "SUCCESS", 3), "PENDING")
			r, _ := round(t, gh, State{}, c, ttl, t0)
			tc.move(pr)
			before := len(gh.calls)
			r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
			if n := deepOf(gh.calls[before:], d4PR); n != 1 {
				t.Fatalf("%s moved: %d deep, want 1", tc.name, n)
			}
			before = len(gh.calls)
			round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
			if n := deepOf(gh.calls[before:], d4PR); n != 0 {
				t.Fatalf("%s, next round: %d deep, want 0", tc.name, n)
			}
		})
	}
}

// Planner row (2): CI that never settles (counts churn every round for 70 min) is read deep at most hourly
// (ChecksStuckEvery), named in the round log, so a stuck check is seen. Deep reads at 0 and 60 min only.
// RED on the old trigger (deep every round) and RED if the guard goes (never re-read after the first).
func TestD4ANeverSettlingCIIsReadHourly(t *testing.T) {
	if ChecksStuckEvery != time.Hour {
		t.Fatalf("ChecksStuckEvery %v", ChecksStuckEvery)
	}
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	d4Run(t, pr, "IN_PROGRESS", "", runs("IN_PROGRESS", 2, "SUCCESS", 3), "PENDING")
	st := State{}
	var deepAt []time.Duration
	named := false
	for i, at := 0, time.Duration(0); at <= 70*time.Minute; i, at = i+1, at+HotEvery {
		pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts = runs("IN_PROGRESS", 2, "SUCCESS", 3+i)
		before := len(gh.calls)
		r, _ := round(t, gh, st, c, ttl, t0.Add(at))
		st = r.State
		if deepOf(gh.calls[before:], d4PR) > 0 {
			deepAt = append(deepAt, at)
		}
		for _, l := range r.Log {
			if strings.Contains(l, fmt.Sprintf("#%d", d4PR)) && strings.Contains(l, "checks unsettled") {
				named = true
			}
		}
	}
	if fmt.Sprint(deepAt) != "[0s 1h0m0s]" {
		t.Fatalf("deep reads at %v, want [0s 1h0m0s]", deepAt)
	}
	if !named {
		t.Fatal("the hourly read of an unsettled CI is not named in the round log")
	}
}

// Row "D4 budget" (fake GitHub: 1 point per call): 30 PRs of ours whose CI churns every round. The rounds every 5 min
// up to the hourly guard (5..55 min) cost the 11 marks calls and no deep read past the first round; the old trigger
// re-reads all 30 deep every round (+3 deep calls per round at DeepBatch 10). At 60 min the guard reads each
// never-settled PR once (TestD4ANeverSettlingCIIsReadHourly). RED on the old trigger.
func TestD4BudgetThirtyChurningPRsCostOnlyTheMarks(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	repo := c.Repos[0]
	tmpl := gh.prs[repo][d4PR]
	var hits []int
	for i := 0; i < 30; i++ {
		n := 200000 + i
		var cp PR
		if err := json.Unmarshal(mustJSON(tmpl), &cp); err != nil {
			t.Fatal(err)
		}
		cp.Number = n
		cp.Head = fmt.Sprintf("%040x", n)
		cp.URL = fmt.Sprintf("https://example.invalid/%s/pull/%d", repo, n)
		d4Run(t, &cp, "IN_PROGRESS", "", runs("IN_PROGRESS", 2, "SUCCESS", 3), "PENDING")
		gh.prs[repo][n] = &cp
		hits = append(hits, n)
	}
	for q := range gh.search {
		gh.search[q] = append(gh.search[q], hits...)
	}
	r, _ := round(t, gh, State{}, c, ttl, t0)
	st := r.State
	total, deep := 0, 0
	for i := 1; i <= 11; i++ {
		for _, n := range hits {
			gh.prs[repo][n].Commits.Nodes[0].Commit.Rollup.Contexts.Counts = runs("IN_PROGRESS", 2, "SUCCESS", 3+i)
		}
		before := len(gh.calls)
		r, calls := round(t, gh, st, c, ttl, t0.Add(time.Duration(i)*HotEvery))
		st = r.State
		total += calls
		for _, n := range hits {
			deep += deepOf(gh.calls[before:], n)
		}
	}
	if deep != 0 || total > 22 {
		t.Fatalf("55 min of churn: %d calls, %d deep reads; want <= 22 (the search and the marks, two calls a round), 0 deep", total, deep)
	}
}

// d4Two sets two named CheckRuns A and B to the given conclusions ("" = IN_PROGRESS) and the counts from them.
func d4Two(t *testing.T, pr *PR, a, b string) {
	t.Helper()
	roll := pr.Commits.Nodes[0].Commit.Rollup
	n := map[string]int{}
	var nodes []Context
	for _, x := range []struct{ name, concl string }{{"A", a}, {"B", b}} {
		c := Context{Typename: "CheckRun", Name: x.name, Status: "COMPLETED", Conclusion: x.concl}
		st := x.concl
		if x.concl == "" {
			c.Status, st = "IN_PROGRESS", "IN_PROGRESS"
		}
		n[st]++
		nodes = append(nodes, c)
	}
	roll.Contexts.Nodes, roll.Contexts.TotalCount, roll.Contexts.Counts = nodes, 2, Counts{}
	for _, st := range []string{"FAILURE", "IN_PROGRESS", "SUCCESS"} {
		if n[st] > 0 {
			roll.Contexts.Counts.Runs = append(roll.Contexts.Counts.Runs, StateCount{st, n[st]})
		}
	}
	roll.State = "FAILURE"
	if n["IN_PROGRESS"] > 0 {
		roll.State = "PENDING"
	}
}

// Review B1: a settle that comes back to the mark of the last deep read (A=SUCCESS B=FAILURE -> both re-run ->
// A=FAILURE B=SUCCESS: the same rollup, counts and merge_state) is read deep once, and the form's per-name checks
// follow. RED on ad7e46d3 (the trigger needs the mark to differ from the deep read's: 0 reads, A stays pass).
func TestD4ASettleBackToTheSameMarkIsReadOnce(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	key := ChildKey(c.Repos[0], d4PR)
	d4Two(t, pr, "SUCCESS", "FAILURE")
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if a, b := formCheck(t, r, key, "A"), formCheck(t, r, key, "B"); a != "pass" || b != "fail" {
		t.Fatalf("first read: A %q B %q", a, b)
	}
	start := len(gh.calls)
	d4Two(t, pr, "", "")
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	d4Two(t, pr, "FAILURE", "SUCCESS")
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if n := deepOf(gh.calls[start:], d4PR); n != 1 {
		t.Fatalf("deep reads over the re-run: %d, want 1 (at the settle)", n)
	}
	if a, b := formCheck(t, r, key, "A"), formCheck(t, r, key, "B"); a != "fail" || b != "pass" {
		t.Fatalf("after the settle: A %q B %q, want fail pass", a, b)
	}
	before := len(gh.calls)
	if _, calls := round(t, gh, r.State, c, ttl, t0.Add(3*HotEvery)); calls != 2 || deepOf(gh.calls[before:], d4PR) != 0 {
		t.Fatalf("settled, read: %d calls, want 2 (the search, the marks) and no deep read", calls)
	}
}

// Planner N1: CI settled -> unsettled (a re-run) with no FORM move: the mark alone takes merge_ready down (ready
// false, naming the running checks) with no deep read, once; the settle's deep read writes merge_ready again.
// RED on ad7e46d3 (no write: a stale merge_ready stays up while the checks run).
func TestD4AReRunTakesMergeReadyDownFromTheMark(t *testing.T) {
	roundSchemas = map[string]json.RawMessage{fixRepo: mergeSchema(t)}
	defer func() { roundSchemas = nil }()
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	key := ChildKey(c.Repos[0], d4PR)
	d4Two(t, pr, "SUCCESS", "SUCCESS")
	pr.Commits.Nodes[0].Commit.Rollup.State = "SUCCESS"
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if _, ok := mrOf(r, key); !ok {
		t.Fatal("first read: no merge_ready (fixture: the repo has merge rules)")
	}
	d4Two(t, pr, "SUCCESS", "")
	before := len(gh.calls)
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	m, ok := mrOf(r, key)
	if deepOf(gh.calls[before:], d4PR) != 0 || !ok || m.Ready || len(m.Missing) != 1 || !strings.Contains(m.Missing[0], "checks running") {
		t.Fatalf("re-run: %d deep, merge_ready %+v (written %v); want 0 deep, ready false naming the running checks", deepOf(gh.calls[before:], d4PR), m, ok)
	}
	d4Two(t, pr, "SUCCESS", "")
	pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts.Runs = append(pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts.Runs, StateCount{"QUEUED", 1})
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if _, ok := mrOf(r, key); ok {
		t.Fatal("still running: merge_ready written again")
	}
	d4Two(t, pr, "SUCCESS", "SUCCESS")
	pr.Commits.Nodes[0].Commit.Rollup.State = "SUCCESS"
	before = len(gh.calls)
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(3*HotEvery))
	if m, ok := mrOf(r, key); deepOf(gh.calls[before:], d4PR) != 1 || !ok || strings.Contains(strings.Join(m.Missing, ";"), "checks running") {
		t.Fatalf("settled: %d deep, merge_ready %+v (written %v); want 1 deep and merge_ready computed again", deepOf(gh.calls[before:], d4PR), m, ok)
	}
}

func mrOf(r Result, key string) (MergeReady, bool) {
	for _, f := range r.Forms {
		if raw, ok := f.Set["merge_ready"]; ok && f.Key == key {
			var m MergeReady
			_ = json.Unmarshal(raw, &m)
			return m, true
		}
	}
	return MergeReady{}, false
}

// Planner N2: the guard is on the clock: CI pending at the deep read and frozen (the digest never moves) for 65 min
// is read deep once at 60 min, named in the round log. RED on ad7e46d3 (no move: never read again).
func TestD4AFrozenPendingCIIsReadHourly(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][d4PR]
	d4Run(t, pr, "IN_PROGRESS", "", runs("IN_PROGRESS", 1, "SUCCESS", 3), "PENDING")
	st := State{}
	var deepAt []time.Duration
	named := false
	for at := time.Duration(0); at <= 65*time.Minute; at += HotEvery {
		before := len(gh.calls)
		r, _ := round(t, gh, st, c, ttl, t0.Add(at))
		st = r.State
		if deepOf(gh.calls[before:], d4PR) > 0 {
			deepAt = append(deepAt, at)
		}
		for _, l := range r.Log {
			if strings.Contains(l, fmt.Sprintf("#%d", d4PR)) && strings.Contains(l, "checks unsettled") {
				named = true
			}
		}
	}
	if fmt.Sprint(deepAt) != "[0s 1h0m0s]" || !named {
		t.Fatalf("frozen pending: deep reads at %v, named %v; want [0s 1h0m0s], true", deepAt, named)
	}
}
