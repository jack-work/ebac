package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// #107 front-load: our own open PRs sit in the "front" tier, whose marks are read every 2 min, while the
// searches that find new PRs keep the hot cadence (5 min).
// frontAuthor is the round fixture's hot rule (hotAuthor) in the front tier.
var frontAuthor = strings.Replace(hotAuthor, `"]}]}`, `"],"tier":"front"}]}`, 1)

// fixRepo is the round fixture's repo (hotAuthor's first).
var fixRepo = func() string {
	var c struct {
		Repos []string `json:"repos"`
	}
	_ = json.Unmarshal([]byte(hotAuthor), &c)
	return c.Repos[0]
}()

// The tier exists, at 2 min. RED while "front" is an unknown tier (ParseConfig refuses it).
func TestTheFrontTierIsTwoMinutes(t *testing.T) {
	if FrontEvery != 2*time.Minute {
		t.Fatalf("FrontEvery %v, want 2m", FrontEvery)
	}
	if d, ok := Every("front"); !ok || d != FrontEvery {
		t.Fatalf("Every(front) = %v %v", d, ok)
	}
	if _, _, err := ParseConfig([]byte(frontAuthor)); err != nil {
		t.Fatalf("front rule refused: %v", err)
	}
}

// A front PR is read every 2 min by its alias in ONE marks call, without a search; the search waits for the hot
// cadence. An unchanged mark costs that one call and no deep read; a moved mark adds one deep read of that PR only.
// RED if front PRs wait for the 5-min tier, if a front tick also searches, or if an unchanged front PR is read deep.
func TestAFrontPRIsReadEveryTwoMinutesWithoutASearch(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, frontAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0) // first round: search + deep reads + forms
	if tr := r.Track[fmt.Sprintf("%s#%d", fixRepo, 905200)]; tr.Tier != "front" {
		t.Fatalf("track tier %q, want front", tr.Tier)
	}

	r, calls := round(t, gh, r.State, c, ttl, t0.Add(FrontEvery-time.Millisecond))
	if calls != 0 {
		t.Fatalf("1 ms before the front tick: %d calls", calls)
	}
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(FrontEvery))
	last := gh.calls[len(gh.calls)-1]
	if calls != 1 || len(r.Forms) != 0 || strings.Contains(last, "search(") ||
		!strings.Contains(last, "p905200: pullRequest(number:905200)") || !strings.Contains(last, "p903800: pullRequest(number:903800)") {
		t.Fatalf("front tick, nothing moved: %d calls, writes %q, query %.200q", calls, keys(r), last)
	}

	gh.prs[fixRepo][905200].UpdatedAt = "2026-11-20T04:03:00Z"
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(2*FrontEvery))
	last = gh.calls[len(gh.calls)-1]
	if calls != 2 || keys(r) != "example-repo-pr-905200" || !strings.Contains(last, "p905200: pullRequest(number:905200){...D}") || strings.Contains(last, "p903800") {
		t.Fatalf("front tick, one moved: %d calls, writes %q, deep %.160q", calls, keys(r), last)
	}
}

// The searches that find new PRs keep the hot cadence when the fastest tier is front: none at 2 or 4 min, one at 5.
// RED if the search cadence follows the fastest tier (a search every 2 min).
func TestSearchesKeepTheHotCadenceWithAFrontRule(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, frontAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	searched := func(from int) bool {
		for _, q := range gh.calls[from:] {
			if strings.Contains(q, "search(") {
				return true
			}
		}
		return false
	}
	for _, at := range []time.Duration{FrontEvery, 2 * FrontEvery} {
		n := len(gh.calls)
		r, _ = round(t, gh, r.State, c, ttl, t0.Add(at))
		if searched(n) {
			t.Fatalf("search at %v (want only at the hot cadence)", at)
		}
	}
	n := len(gh.calls)
	round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if !searched(n) {
		t.Fatalf("no search at %v", HotEvery)
	}
}
