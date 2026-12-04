package ghcache

import (
	"strings"
	"testing"
	"time"
)

// #71gg-d3b (12-04): a search answers SearchFirst (100) PRs per page. Before d3b a search past 100 was read no
// further: the PRs past the first 100 stayed untracked even at max 160, and the search counted as incomplete every
// round (so it untracked nothing). Now the search is read on, page by page after its cursor, up to SearchPages (3).

const d3bQuery = "repo:" + capRepo + " is:pr is:open author:our-author"

// 130 open PRs in one author search, max 160: one round reads the second page and admits all 130. RED before d3b:
// only the first 100 are read, 30 are never tracked, and no second page is asked.
func TestD3BASearchOf130IsReadPastItsFirst100(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 130), max: 160, ttl: 24 * time.Hour}, now)
	r := w.run(t, now, false)
	if got := strings.Join(w.gh.fakeGH.searchPages, "|"); got != d3bQuery+" after:100" {
		t.Fatalf("follow-up pages asked %q, want exactly %q", got, d3bQuery+" after:100")
	}
	if len(w.kids) != 130 {
		t.Fatalf("forms %d after one round, want 130: log %v", len(w.kids), r.Log)
	}
	for _, n := range seq(101, 30) {
		if _, ok := w.kids[ChildKey(capRepo, n)]; !ok {
			t.Fatalf("PR %d (past the first page) not tracked: log %v", n, r.Log)
		}
	}
	if log := strings.Join(r.Log, "\n"); strings.Contains(log, "nothing untracked this round") {
		t.Fatalf("a fully read search counted incomplete: %s", log)
	}
}

// A search read whole across two pages is COMPLETE: a PR it no longer answers is untracked like any other. RED
// before d3b: a search of 130 is never complete, so PR 5 stays OPEN for good.
func TestD3BASearchReadWholeAcrossPagesUntracksAPRItNoLongerAnswers(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 130), max: 160, ttl: 24 * time.Hour}, now)
	w.run(t, now, false)
	w.gh.fakeGH.search[d3bQuery] = append(seq(1, 4), seq(6, 125)...) // PR 5 left the search (129 PRs)
	r := w.run(t, now.Add(HotEvery), false)
	if got := r.Track[capRepo+"#5"].State; got != "UNTRACKED" {
		t.Fatalf("PR 5 after a complete two-page search no longer answers it: %q, want UNTRACKED: log %v", got, r.Log)
	}
	if got := r.Track[capRepo+"#130"].State; got != "OPEN" {
		t.Fatalf("PR 130 (on page 2, still answered): %q, want OPEN", got)
	}
}

// A follow-up page that fails: the first page stands (100 tracked), the search counts incomplete and untracks
// nothing, and the log names the unread page. RED if a failed page aborts the round, or if the search still counts
// complete (PR 5, gone from page 1, would be untracked on an answer that is not whole).
func TestD3BAFailedPageKeepsThePagesReadAndUntracksNothing(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 130), max: 160, ttl: 24 * time.Hour}, now)
	w.gh.fakeGH.failSearchPage = true
	r := w.run(t, now, false)
	if len(w.kids) != 100 {
		t.Fatalf("forms %d with page 2 failing, want the first page's 100: log %v", len(w.kids), r.Log)
	}
	want := "search s0 (" + d3bQuery + "): page 2 unread"
	if log := strings.Join(r.Log, "\n"); !strings.Contains(log, want) {
		t.Fatalf("log lacks %q:\n%s", want, log)
	}
	w.gh.fakeGH.search[d3bQuery] = append(seq(1, 4), seq(6, 125)...) // PR 5 left page 1
	r = w.run(t, now.Add(HotEvery), false)
	if got := r.Track[capRepo+"#5"].State; got != "OPEN" {
		t.Fatalf("PR 5 on an incomplete search: %q, want OPEN (nothing untracked)", got)
	}
}

// A search is read at most 3 pages (SearchPages): a search of 350 PRs reads pages 2 and 3 and never a 4th, and
// counts incomplete (300 of 350 read). RED if the bound is gone (a 4th page, after:300, is asked) or is not 3.
func TestD3BASearchIsReadAtMostThreePages(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 350), max: 160, ttl: 24 * time.Hour}, now)
	r := w.run(t, now, false)
	want := d3bQuery + " after:100|" + d3bQuery + " after:200"
	if got := strings.Join(w.gh.fakeGH.searchPages, "|"); got != want {
		t.Fatalf("follow-up pages asked %q, want %q", got, want)
	}
	wantLog := "search s0 (" + d3bQuery + "): 350 PRs, 300 read in 3 page(s); nothing untracked this round"
	if log := strings.Join(r.Log, "\n"); !strings.Contains(log, wantLog) {
		t.Fatalf("log lacks %q:\n%s", wantLog, log)
	}
}

// GitHub's issueCount is an estimate: a search cut at the page bound counts incomplete even when its count says
// every PR was read (here it says 100 of 350). RED if completeness trusts the count alone: the cut search would
// count complete and untrack PR 350, which it answers on a page it never read.
func TestD3BASearchCutAtThePageBoundIsIncompleteThoughItsCountUndershoots(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 350), max: 160, ttl: 24 * time.Hour}, now)
	w.gh.fakeGH.searchTotal = 100
	r := w.run(t, now, false)
	wantLog := "search s0 (" + d3bQuery + "): 100 PRs, 300 read in 3 page(s); nothing untracked this round"
	if log := strings.Join(r.Log, "\n"); !strings.Contains(log, wantLog) {
		t.Fatalf("log lacks %q:\n%s", wantLog, log)
	}
}

// Search cursors are offsets: a page-1 PR that leaves the search before page 2 is asked shifts the rest down one,
// so the PR at the old offset 100 is on no page read, while the PRs read (129) equal the new count (129). The pages
// disagree on the count (130, then 129), so the search is incomplete and untracks nothing. RED at 81efc9c (review
// F1): read == the last page's count counts complete, and PR 101, open and still answered, is untracked.
func TestD3BASearchThatMovesBetweenPagesIsIncomplete(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 130), max: 160, ttl: 24 * time.Hour}, now)
	w.run(t, now, false)
	w.gh.fakeGH.beforePage = func() { // PR 50 leaves the search after page 1 is answered
		w.gh.fakeGH.search[d3bQuery] = append(seq(1, 49), seq(51, 80)...)
	}
	r := w.run(t, now.Add(HotEvery), false)
	if got := r.Track[capRepo+"#101"].State; got != "OPEN" {
		t.Fatalf("PR 101 (skipped by the shifted page 2, still open): %q, want OPEN: log %v", got, r.Log)
	}
	if got := r.Track[capRepo+"#50"].State; got != "OPEN" {
		t.Fatalf("PR 50 on a search that moved between pages: %q, want OPEN (nothing untracked)", got)
	}
	want := "search s0 (" + d3bQuery + "): moved between pages (130 PRs, then 129); nothing untracked this round"
	if log := strings.Join(r.Log, "\n"); !strings.Contains(log, want) {
		t.Fatalf("log lacks %q:\n%s", want, log)
	}
}

// A search that reorders between pages with the same count: PR 1 moves to the end before page 2 is asked, so page 2
// answers PR 1 again and PR 101 on no page. 130 nodes were read, but 129 distinct PRs: incomplete, nothing untracked.
// RED if the search counts nodes, not distinct PRs (review F1): 130 read == 130 counts complete and PR 101 is untracked.
func TestD3BASearchThatReordersBetweenPagesCountsDistinctPRs(t *testing.T) {
	now := time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{fresh: seq(1, 130), max: 160, ttl: 24 * time.Hour}, now)
	w.run(t, now, false)
	w.gh.fakeGH.beforePage = func() { // PR 1 moves to the end after page 1 is answered
		w.gh.fakeGH.search[d3bQuery] = append(seq(2, 129), 1)
	}
	r := w.run(t, now.Add(HotEvery), false)
	if got := r.Track[capRepo+"#101"].State; got != "OPEN" {
		t.Fatalf("PR 101 (on no page after the reorder, still open): %q, want OPEN: log %v", got, r.Log)
	}
	want := "search s0 (" + d3bQuery + "): 130 PRs, 129 read in 2 page(s); nothing untracked this round"
	if log := strings.Join(r.Log, "\n"); !strings.Contains(log, want) {
		t.Fatalf("log lacks %q:\n%s", want, log)
	}
}
