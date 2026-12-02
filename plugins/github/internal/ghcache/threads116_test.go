package ghcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// #116 (12-02: ebac read the OLDEST 50 review threads; a busy PR had 72, so an open thread past the 50 was
// never seen). A PR with 72 threads, the 60th unresolved: the round pages the rest by cursor and its gh holds all 72.
// RED with no paging: 50 threads, the unresolved one missing.
func threadWorld(t *testing.T, n, threads int) (*fakeGH, *PR) {
	gh := world(t)
	gh.prs["acme/widget"] = map[int]*PR{}
	pr := synthPR(t, n, "our-author", nil, false, threads)
	for i := range pr.Threads.Nodes {
		pr.Threads.Nodes[i].Resolved = i != 59 // only the 60th thread is open
	}
	gh.prs["acme/widget"][n] = pr
	return gh, pr
}

func ghWritten(t *testing.T, r Result, key string) GH {
	t.Helper()
	for _, f := range r.Forms {
		if f.Key == key {
			var g GH
			if err := json.Unmarshal(f.Set["gh"], &g); err != nil {
				t.Fatal(err)
			}
			return g
		}
	}
	t.Fatalf("no write of %s: %s", key, keys(r))
	return GH{}
}

func TestAPRWithMoreThanFiftyThreadsIsReadWhole(t *testing.T) {
	gh, _ := threadWorld(t, 4000, 72)
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4000]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	g := ghWritten(t, r, "widget-pr-4000")
	if len(g.Threads) != 72 || g.ThreadsTotal != 72 {
		t.Fatalf("threads read %d of %d (want 72 of 72)", len(g.Threads), g.ThreadsTotal)
	}
	if th, ok := g.Threads["PRRT_4000_60"]; !ok || th.Resolved {
		t.Fatalf("the open thread on page 2: %+v (present %v)", th, ok)
	}
	pages := 0
	for _, q := range gh.calls {
		if strings.HasPrefix(q, "{ rt0: node(") {
			pages++
		}
	}
	if pages != 1 {
		t.Fatalf("%d thread page queries (want 1 for 22 threads past the first 50)", pages)
	}
}

// A PR with 50 or fewer threads is never paged (no extra query, no extra points).
func TestFiftyThreadsAreNotPaged(t *testing.T) {
	gh, _ := threadWorld(t, 4001, 50)
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4001]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if g := ghWritten(t, r, "widget-pr-4001"); len(g.Threads) != 50 {
		t.Fatalf("threads %d (want 50)", len(g.Threads))
	}
	for _, q := range gh.calls {
		if strings.HasPrefix(q, "{ rt0: node(") {
			t.Fatalf("a 50-thread PR was paged: %s", q)
		}
	}
}

// The byte bound: a PR whose later pages pass MaxThreadBytes keeps what it read, threads_total stays above it (so
// readers fail closed) and the round names it.
func TestTheThreadByteBoundIsNamedAndLeavesTheTotalAbove(t *testing.T) {
	old := MaxThreadBytes
	MaxThreadBytes = 1
	defer func() { MaxThreadBytes = old }()
	gh, _ := threadWorld(t, 4002, 72)
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4002]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	g := ghWritten(t, r, "widget-pr-4002")
	if len(g.Threads) != 50 || g.ThreadsTotal != 72 {
		t.Fatalf("bound hit: threads %d of %d (want 50 of 72)", len(g.Threads), g.ThreadsTotal)
	}
	if !strings.Contains(strings.Join(r.Log, "\n"), "widget-pr-4002: review threads truncated: 50 of 72 read") {
		t.Fatalf("the bound is not named: %v", r.Log)
	}
}

// merge_ready fails closed on truncated threads: 'threads truncated: N of M read' and not ready.
func TestMergeReadyFailsClosedOnTruncatedThreads(t *testing.T) {
	g := readyGH()
	g.Threads = map[string]Thread{"a": {Resolved: true}}
	g.ThreadsTotal = 72
	m := mergeCase{g: g}.run(t)
	if m == nil || m.Ready || strings.Join(m.Missing, "|") != "threads truncated: 1 of 72 read" {
		t.Fatalf("got %+v", m)
	}
	g.ThreadsTotal = 1
	if m := (mergeCase{g: g}).run(t); m == nil || !m.Ready {
		t.Fatalf("all threads read: got %+v", m)
	}
}

// #116 + a busy PR (12-02: 35 threads, the form-size trim dropped them ALL, 0 of 35 kept): the trim cuts
// thread paths, then RESOLVED threads (counted in threads_resolved_cut), and keeps every open one; readers count
// threads kept + resolved cut against threads_total. Only if the open threads alone pass MaxForm are threads dropped,
// and that is named. RED: all 35 dropped.
func TestTheFormTrimKeepsOpenThreadsAndCountsTheResolvedCut(t *testing.T) {
	// 150 threads with 120-byte ids: cutting the paths alone cannot fit 16 KB, so the resolved ones must go.
	pr := synthPR(t, 4003, "our-author", nil, false, 150)
	long := strings.Repeat("aether_rust/crates/aether_runtime/src/very/deep/module/path/", 12)
	for i := range pr.Threads.Nodes {
		pr.Threads.Nodes[i].ID = fmt.Sprintf("PRRT_%0115d", i+1)
		pr.Threads.Nodes[i].Path = long + strconv.Itoa(i)
		pr.Threads.Nodes[i].Resolved = i != 7 // one open thread
	}
	open8 := fmt.Sprintf("PRRT_%0115d", 8)
	g := GHOf(pr)
	fw, _, _ := entityWrite("widget-pr-4003", pr, g, nil, &Entity{Repo: "acme/widget", N: 4003}, t0, "", nil)
	var got GH
	if err := json.Unmarshal(fw.Set["gh"], &got); err != nil {
		t.Fatal(err)
	}
	if th, ok := got.Threads[open8]; !ok || th.Resolved {
		t.Fatalf("the open thread was trimmed away: kept %d threads", len(got.Threads))
	}
	if got.ThreadsResolvedCut == 0 || len(got.Threads)+got.ThreadsResolvedCut != 150 || got.ThreadsTotal != 150 {
		t.Fatalf("kept %d + resolved cut %d (want 150 of %d, some resolved cut)", len(got.Threads), got.ThreadsResolvedCut, got.ThreadsTotal)
	}
	m := mergeCase{g: func() GH {
		r := readyGH()
		r.Threads, r.ThreadsTotal, r.ThreadsResolvedCut = got.Threads, 150, got.ThreadsResolvedCut
		return r
	}()}.run(t)
	if m == nil || !m.Ready {
		t.Fatalf("a trimmed-but-whole thread set reads as truncated: %+v", m)
	}
}

// More than two pages: 130 threads take the deep read's 50 and two later pages; all 130 read, two page queries.
func TestThreadsPastTwoPagesAreAllRead(t *testing.T) {
	gh, _ := threadWorld(t, 4004, 130)
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4004]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if g := ghWritten(t, r, "widget-pr-4004"); len(g.Threads)+g.ThreadsResolvedCut != 130 {
		t.Fatalf("threads %d + cut %d (want 130)", len(g.Threads), g.ThreadsResolvedCut)
	}
	pages := 0
	for _, q := range gh.calls {
		if strings.HasPrefix(q, "{ rt0: node(") {
			pages++
		}
	}
	if pages != 2 {
		t.Fatalf("%d page queries (want 2)", pages)
	}
}

// Review r1 B1: the byte bound keeps the threads that fit of a page (append per thread), never drops the page whole.
func TestTheByteBoundKeepsThePartOfAPageThatFits(t *testing.T) {
	old := MaxThreadBytes
	MaxThreadBytes = 2500 // about a dozen synthesized threads
	defer func() { MaxThreadBytes = old }()
	gh, _ := threadWorld(t, 4005, 72)
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4005]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	g := ghWritten(t, r, "widget-pr-4005")
	if len(g.Threads) <= 50 || len(g.Threads) >= 72 || g.ThreadsTotal != 72 {
		t.Fatalf("threads %d of %d (want a partial page: 51-71 of 72)", len(g.Threads), g.ThreadsTotal)
	}
}

// Review r1 B2: a thread born while paging (the first page said 100, there are 101) and a stop with a next page left
// must leave threads_total above the threads read: never "100 of 100" with one unread.
func TestAStopWithANextPageLeavesTheTotalAboveTheRead(t *testing.T) {
	old := MaxPageAliasesPerRound
	MaxPageAliasesPerRound = 1
	defer func() { MaxPageAliasesPerRound = old }()
	gh, pr := threadWorld(t, 4006, 101)
	pr.Threads.TotalCount = 100 // the deep read's count, before the 101st thread was born
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4006]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	g := ghWritten(t, r, "widget-pr-4006")
	if len(g.Threads) != 100 || g.ThreadsTotal <= len(g.Threads) {
		t.Fatalf("threads %d of %d (want 100 read and the total above it)", len(g.Threads), g.ThreadsTotal)
	}
}

// Review r1 B3: a failed page query reads the PR deep again next round (Redo), and that round pages it whole.
func TestAFailedPageIsReadAgainNextRound(t *testing.T) {
	gh, _ := threadWorld(t, 4007, 72)
	fails := 1
	gh.failGQL = func(q string) error {
		if strings.HasPrefix(q, "{ rt0: node(") && fails > 0 {
			fails--
			return errors.New("HTTP 502")
		}
		return nil
	}
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4007]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if e := r.State.Entities["widget-pr-4007"]; e == nil || !e.Redo {
		t.Fatalf("a failed page did not ask for a read next round: %+v", e)
	}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	if g := ghWritten(t, r, "widget-pr-4007"); len(g.Threads) != 72 {
		t.Fatalf("next round: threads %d (want 72)", len(g.Threads))
	}
}

// Review r1 I1: the epoch is raised, so every PR already read at the old epoch (threads cut at 50) is read once more.
func TestTheDeepEpochIsRaisedForThreadPaging(t *testing.T) {
	if DeepEpoch != 2 {
		t.Fatalf("DeepEpoch %d (want 2: #116 thread paging)", DeepEpoch)
	}
}

// Review r1 B2, the refresh alone: a thread born while paging (the first page said 100, 101 exist) and paging read to
// the end: the total is the page's 101, not the stale 100.
func TestAPagesTotalRefreshesTheCount(t *testing.T) {
	gh, pr := threadWorld(t, 4008, 101)
	pr.Threads.TotalCount = 100
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4008]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if g := ghWritten(t, r, "widget-pr-4008"); len(g.Threads) != 101 || g.ThreadsTotal != 101 {
		t.Fatalf("threads %d of %d (want 101 of 101)", len(g.Threads), g.ThreadsTotal)
	}
}

// Review r1 B2, the stop alone: GitHub's counts stay stale (100) while a next page remains: the stop still leaves
// the total above the 100 read.
func TestAStopWithStaleCountsStillLeavesTheTotalAbove(t *testing.T) {
	old := MaxPageAliasesPerRound
	MaxPageAliasesPerRound = 1
	defer func() { MaxPageAliasesPerRound = old }()
	gh, pr := threadWorld(t, 4009, 101)
	pr.Threads.TotalCount = 100
	gh.pageStale = true
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4009]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if g := ghWritten(t, r, "widget-pr-4009"); len(g.Threads) != 100 || g.ThreadsTotal <= 100 {
		t.Fatalf("threads %d of %d (want 100 read, the total above it)", len(g.Threads), g.ThreadsTotal)
	}
}

// Review r1 B3, an alias error: the query answers but the PR's page alias fails: read deep again next round.
func TestAFailedPageAliasIsReadAgainNextRound(t *testing.T) {
	gh, _ := threadWorld(t, 4010, 72)
	gh.pageAliasFail = 1
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4010]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if e := r.State.Entities["widget-pr-4010"]; e == nil || !e.Redo {
		t.Fatalf("a failed page alias did not ask for a read next round: %+v", e)
	}
}

// Review r2 B1: at the REAL bound (no test override), a PR with 100 threads past the first page, each carrying three
// ~1 KB comment bodies (~300 KB of later pages), is read whole: no permanent 'threads truncated'.
func TestAHundredThreadsPastPageOneWithRealBodiesAreReadWhole(t *testing.T) {
	gh, pr := threadWorld(t, 4011, 150)
	body := strings.Repeat("a review note with a long body ", 34) // ~1 KB
	for i := range pr.Threads.Nodes {
		pr.Threads.Nodes[i].Comments.TotalCount = 3
		pr.Threads.Nodes[i].Comments.Nodes = nil
		for j := 0; j < 3; j++ {
			pr.Threads.Nodes[i].Comments.Nodes = append(pr.Threads.Nodes[i].Comments.Nodes, Comment{
				ID: fmt.Sprintf("PRRC_%d_%d_%d", 4011, i, j), Author: &Login{Login: "reviewer"}, Body: body,
				CreatedAt: "2026-11-20T04:00:00Z", UpdatedAt: "2026-11-20T04:00:00Z"})
		}
	}
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[4011]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	g := ghWritten(t, r, "widget-pr-4011")
	if len(g.Threads)+g.ThreadsResolvedCut != 150 || g.ThreadsTotal != 150 {
		t.Fatalf("threads %d + cut %d of %d (want all 150 at the real bound)", len(g.Threads), g.ThreadsResolvedCut, g.ThreadsTotal)
	}
	if strings.Contains(strings.Join(r.Log, "\n"), "review threads truncated") {
		t.Fatalf("named truncated at the real bound: %v", r.Log)
	}
}

// Budget (strategist, 12-02: ebac under 250 GraphQL points an hour): later thread pages are capped per ROUND, not
// per batch: 12 PRs each needing one later page in one round: MaxPageAliasesPerRound (4) are paged, the other 8 stay
// truncated (named) and are read again next round, which pages them.
func TestLaterThreadPagesAreCappedPerRound(t *testing.T) {
	gh := world(t)
	gh.prs["acme/widget"] = map[int]*PR{}
	var nums []string
	for i := 0; i < 12; i++ {
		n := 4100 + i
		gh.prs["acme/widget"][n] = synthPR(t, n, "our-author", nil, false, 60)
		nums = append(nums, strconv.Itoa(n))
	}
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[`+strings.Join(nums, ",")+`]}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	aliases := 0
	for _, q := range gh.calls {
		if strings.HasPrefix(q, "{ rt0: node(") {
			aliases += strings.Count(q, ": node(id:")
		}
	}
	if aliases != MaxPageAliasesPerRound || MaxPageAliasesPerRound != 4 {
		t.Fatalf("%d page aliases in one round (want the cap, 4)", aliases)
	}
	whole, again := 0, 0
	for _, n := range nums {
		k := "widget-pr-" + n
		if g := ghWritten(t, r, k); len(g.Threads) == 60 {
			whole++
		} else if e := r.State.Entities[k]; e != nil && e.Redo {
			again++
		}
	}
	if whole != 4 || again != 8 {
		t.Fatalf("whole %d, read again next round %d (want 4 and 8)", whole, again)
	}
}

// r4 (depth-first, longest wait first). bigWorld: PRs numbered from n, each with threads review threads.
func bigWorld(t *testing.T, sizes map[int]int) *fakeGH {
	gh := world(t)
	gh.prs["acme/widget"] = map[int]*PR{}
	for n, threads := range sizes {
		gh.prs["acme/widget"][n] = synthPR(t, n, "our-author", nil, false, threads)
	}
	return gh
}

func bigCfg(t *testing.T, nums ...int) (*Config, time.Duration) {
	var ns []string
	for _, n := range nums {
		ns = append(ns, strconv.Itoa(n))
	}
	return cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","prs":[`+strings.Join(ns, ",")+`]}]}`)
}

func threadsOf(t *testing.T, r Result, n int) int {
	t.Helper()
	k := "widget-pr-" + strconv.Itoa(n)
	for _, f := range r.Forms {
		if f.Key == k {
			var g GH
			_ = json.Unmarshal(f.Set["gh"], &g)
			return len(g.Threads) + g.ThreadsResolvedCut
		}
	}
	return -1 // not written this round
}

// Two PRs of 151 threads (3 later pages each, the round's budget 4): each ends whole within N = 2 rounds.
func TestTwoPRsOf151ThreadsEndWholeWithinTwoRounds(t *testing.T) {
	gh := bigWorld(t, map[int]int{4200: 151, 4201: 151})
	c, ttl := bigCfg(t, 4200, 4201)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	whole := map[int]bool{}
	for _, n := range []int{4200, 4201} {
		whole[n] = threadsOf(t, r, n) == 151
	}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	for _, n := range []int{4200, 4201} {
		whole[n] = whole[n] || threadsOf(t, r, n) == 151
	}
	if !whole[4200] || !whole[4201] {
		t.Fatalf("after 2 rounds whole: %v (want both)", whole)
	}
}

// Four PRs of 101 threads (2 later pages each): all whole within N = 2 rounds.
func TestFourPRsOf101ThreadsEndWholeWithinTwoRounds(t *testing.T) {
	ns := []int{4210, 4211, 4212, 4213}
	gh := bigWorld(t, map[int]int{4210: 101, 4211: 101, 4212: 101, 4213: 101})
	c, ttl := bigCfg(t, ns...)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	whole := map[int]bool{}
	for _, n := range ns {
		whole[n] = threadsOf(t, r, n) == 101
	}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	for _, n := range ns {
		whole[n] = whole[n] || threadsOf(t, r, n) == 101
	}
	for _, n := range ns {
		if !whole[n] {
			t.Fatalf("after 2 rounds whole: %v (want all four)", whole)
		}
	}
}

// A PR of 251 threads needs 5 later pages, past the round's whole budget: it is named fail-closed, never read again
// for paging, and never takes the budget from a PR that fits (a 101-thread PR beside it ends whole in round 1).
func TestAPRPastTheWholeBudgetIsNamedAndStarvesNoOne(t *testing.T) {
	gh := bigWorld(t, map[int]int{4220: 251, 4221: 101})
	c, ttl := bigCfg(t, 4220, 4221)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if got := threadsOf(t, r, 4221); got != 101 {
		t.Fatalf("the 101-thread PR read %d threads (want 101: the 251 one must not take the budget)", got)
	}
	if !strings.Contains(strings.Join(r.Log, "\n"), "widget-pr-4220: 251 review threads need 5 later pages, past the round's 4: not paged") {
		t.Fatalf("the 251-thread PR is not named: %v", r.Log)
	}
	if e := r.State.Entities["widget-pr-4220"]; e == nil || e.Redo {
		t.Fatalf("the 251-thread PR is read again for nothing: %+v", e)
	}
}

// A newly truncated PR never starves an older one: the one waiting since round 1 is paged first in round 2, though
// the new one has the lower number.
func TestANewTruncatedPRNeverStarvesAnOlderOne(t *testing.T) {
	gh := bigWorld(t, map[int]int{4231: 151, 4232: 151})
	c, ttl := bigCfg(t, 4231, 4232)
	r, _ := round(t, gh, State{}, c, ttl, t0) // 4231 whole (3 pages), 4232 waits (1 page left in the budget)
	if threadsOf(t, r, 4232) == 151 {
		t.Fatalf("setup: 4232 read whole in round 1")
	}
	gh.prs["acme/widget"][4230] = synthPR(t, 4230, "our-author", nil, false, 151) // new, lower number
	c, ttl = bigCfg(t, 4230, 4231, 4232)
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	if threadsOf(t, r, 4232) != 151 {
		t.Fatalf("round 2: the PR waiting since round 1 read %d (want 151 first)", threadsOf(t, r, 4232))
	}
}
