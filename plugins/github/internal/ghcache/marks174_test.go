package ghcache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// #174: one marks call over every due PR reached 35 KB and timed out on GitHub (gh-cache round 2445,
// 2026-12-04), failing the whole round.

var marksAliasRe = regexp.MustCompile(`p(\d+): pullRequest\(number:\d+\)\{number updatedAt`)

// many tracks n extra PRs (200000..) through the author search and returns the gh, the config and the
// state after a first round (every PR known, so the next round asks each its mark).
func many(t *testing.T, n int) (*fakeGH, *Config, State) {
	t.Helper()
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	repo := c.Repos[0]
	tmpl := gh.prs[repo][d4PR]
	var hits []int
	for i := 0; i < n; i++ {
		num := 200000 + i
		var cp PR
		if err := json.Unmarshal(mustJSON(tmpl), &cp); err != nil {
			t.Fatal(err)
		}
		cp.Number = num
		cp.Head = fmt.Sprintf("%040x", num)
		cp.URL = fmt.Sprintf("https://example.invalid/%s/pull/%d", repo, num)
		gh.prs[repo][num] = &cp
		hits = append(hits, num)
	}
	for q := range gh.search {
		gh.search[q] = append(gh.search[q], hits...)
	}
	r, _ := round(t, gh, State{}, c, ttl, t0)
	return gh, c, r.State
}

func marksCalls(calls []string) []string {
	var out []string
	for _, q := range calls {
		if marksAliasRe.MatchString(q) {
			out = append(out, q)
		}
	}
	return out
}

// Row "cut": the ~88 due PRs are asked in calls of at most 40 aliases and 12000 bytes (MarksBatchRefs,
// MarksBatchBytes, stated literally), no PR twice. RED before #174: one call carries every alias.
func TestMarksReadIsCutUnderTheCaps(t *testing.T) {
	gh, c, st := many(t, 85)
	_, ttl := cfg(t, hotAuthor)
	before := len(gh.calls)
	round(t, gh, st, c, ttl, t0.Add(HotEvery))
	calls := marksCalls(gh.calls[before:])
	seen := map[string]int{}
	total := 0
	for i, q := range calls {
		as := marksAliasRe.FindAllStringSubmatch(q, -1)
		if len(as) > 40 || len(q) > 12000 {
			t.Fatalf("marks call %d of %d: %d aliases, %d bytes; want <= 40 and <= 12000", i+1, len(calls), len(as), len(q))
		}
		for _, a := range as {
			seen[a[1]]++
			total++
		}
	}
	if total <= 40 || len(calls) < 2 {
		t.Fatalf("%d PR aliases in %d marks call(s); want > 40 due PRs cut into >= 2 calls (the fixture must exercise the cut)", total, len(calls))
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("PR %s asked %d times across the marks calls; want exactly 1", k, n)
		}
	}
}

// Row "one call fails": a later marks call that GitHub times out is split in two; the half holding the bad PR is
// left unread this round (logged), the rest stands and the round succeeds. RED before #174: the round fails.
func TestMarksReadOneFailedCallKeepsTheOthers(t *testing.T) {
	gh, c, st := many(t, 85)
	_, ttl := cfg(t, hotAuthor)
	bad := "p200050: pullRequest(number:200050){number updatedAt"
	// 200045 (in the half that stays unread) leaves the search: an unread round must not untrack it.
	repo := c.Repos[0]
	for q, ns := range gh.search {
		var keep []int
		for _, n := range ns {
			if n != 200045 {
				keep = append(keep, n)
			}
		}
		gh.search[q] = keep
	}
	gh.failGQL = func(q string) error {
		if strings.Contains(q, bad) {
			return errors.New("graphql: Something went wrong while executing your query. This may be the result of a timeout")
		}
		return nil
	}
	before := len(gh.calls)
	r, err := Run(context.Background(), gh, st, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(HotEvery), Children: gh.children, Landed: gh.landed})
	if err != nil {
		t.Fatalf("round failed: %v; want one unread half, the round kept", err)
	}
	unread := 0
	for _, l := range r.Log {
		if strings.Contains(l, "refs unread this round") {
			unread++
		}
	}
	if unread != 1 {
		t.Fatalf("%d 'unread' log lines; want 1 (the half holding PR 200050): %q", unread, r.Log)
	}
	// The other half of the failed call was asked again on its own and answered.
	ok := false
	for _, q := range marksCalls(gh.calls[before:]) {
		if !strings.Contains(q, bad) && strings.Contains(q, "p200079: pullRequest(number:200079){number updatedAt") && !strings.Contains(q, "p200040: pullRequest") {
			ok = true
		}
	}
	if !ok {
		t.Fatalf("the failed call's other half (200060..200079) was not asked on its own")
	}
	if e := r.State.Entities[ChildKey(repo, 200045)]; e == nil || !e.EndedAt.IsZero() {
		t.Fatalf("PR 200045 (unread, out of the search) = %+v; want still tracked, not ended (the round is incomplete)", e)
	}
}

// Rejecting witness: the FIRST marks call (it carries the searches) still fails the round, as before #174.
func TestMarksReadFirstCallStillFailsTheRound(t *testing.T) {
	gh, c, st := many(t, 85)
	_, ttl := cfg(t, hotAuthor)
	gh.failGQL = func(q string) error {
		if strings.Contains(q, "s0: search(") { // the first marks call: it carries the searches
			return errors.New("graphql: timeout")
		}
		return nil
	}
	_, err := Run(context.Background(), gh, st, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(HotEvery), Children: gh.children, Landed: gh.landed})
	if err == nil || err.Error() != "marks read: graphql: timeout" {
		t.Fatalf("err = %v; want 'marks read: graphql: timeout'", err)
	}
}
