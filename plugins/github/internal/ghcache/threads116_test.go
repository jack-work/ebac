package ghcache

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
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
