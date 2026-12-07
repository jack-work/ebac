package ghcache

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// #search-split: the first marks call carried EVERY search plus up to 40 PR marks. Live (gh-cache, an internal repo,
// 2026-12-07): the 4 searches alone take 9.1-9.2 s in one call (GitHub's GraphQL limit is ~10 s; mergeability per
// PR dominates), so the 11,930 B first call timed out in 3 of 4 real rounds and failed every one of them.

// twoAuthors is a config with two searches (one per author) over the world's repo.
const twoAuthors = `{"repos":["example-org/example-repo"],"rules":[{"author":["user-o","user-p"]}]}`

// splitWorld is world() with user-p's search finding 908100; user-o's finds 903800 + 905200.
func splitWorld(t *testing.T) *fakeGH {
	gh := world(t)
	gh.search["repo:example-org/example-repo is:pr is:open author:user-p"] = []int{908100}
	return gh
}

func searchCalls(calls []string) []string {
	var out []string
	for _, q := range calls {
		if searchAliasRe.MatchString(q) && !strings.Contains(q, ", after:") {
			out = append(out, q)
		}
	}
	return out
}

// Row "each search alone": every search is its own call, and no search call carries a PR or issue mark.
// RED before the split: one call carries both searches and the due marks.
func TestSearchSplitEachSearchIsItsOwnCall(t *testing.T) {
	gh := splitWorld(t)
	c, ttl := cfg(t, twoAuthors)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	before := len(gh.calls)
	round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	calls := searchCalls(gh.calls[before:])
	if len(calls) != 2 {
		t.Fatalf("%d search call(s) in the second round; want 2 (one per search): %q", len(calls), calls)
	}
	for _, q := range calls {
		if n := len(searchAliasRe.FindAllString(q, -1)); n != 1 {
			t.Fatalf("a search call carries %d searches; want 1: %s", n, q)
		}
		if prAliasRe.MatchString(q) || issueAliasRe.MatchString(q) || eitherAliasRe.MatchString(q) || repoAliasRe.MatchString(q) {
			t.Fatalf("a search call carries marks; want the search alone: %s", q)
		}
	}
}

// failSearch times out every call holding the given search query.
func failSearch(gh *fakeGH, query string) {
	gh.failGQL = func(q string) error {
		if strings.Contains(q, `search(query:"`+query+`"`) {
			return errors.New("graphql: Something went wrong while executing your query. This may be the result of a timeout")
		}
		return nil
	}
}

// Row "one search fails": the round goes on (the other search and the marks are read), says the search unread,
// and is incomplete: a PR only the failed search would find again is not untracked. RED before the split: the
// round fails ("marks read: ...").
func TestSearchSplitOneFailedSearchKeepsTheRound(t *testing.T) {
	gh := splitWorld(t)
	c, ttl := cfg(t, twoAuthors)
	r0, _ := round(t, gh, State{}, c, ttl, t0)
	repo := c.Repos[0]
	if r0.State.Entities[ChildKey(repo, 908100)] == nil {
		t.Fatal("fixture: user-p's search did not track 908100 in the first round")
	}
	failSearch(gh, "repo:example-org/example-repo is:pr is:open author:user-p")
	r, err := Run(context.Background(), gh, r0.State, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(HotEvery), Children: gh.children, Landed: gh.landed})
	if err != nil {
		t.Fatalf("round failed: %v; want the round kept, the search unread", err)
	}
	if len(r.Unread) != 1 || !strings.Contains(r.Unread[0], "author:user-p") {
		t.Fatalf("Unread = %q; want one entry naming the failed search", r.Unread)
	}
	if e := r.State.Entities[ChildKey(repo, 908100)]; e == nil || !e.EndedAt.IsZero() {
		t.Fatalf("908100 (found only by the failed search) = %+v; want still tracked, not ended (the round is incomplete)", e)
	}
	if e := r.State.Entities[ChildKey(repo, 903800)]; e == nil || !e.MarkAt.Equal(t0.Add(HotEvery)) {
		t.Fatalf("903800 (the other search's) = %+v; want read this round", e)
	}
}

// Rows "visible" + control (backend-planner's condition): a round with an unread search is NOT a success for
// health: last_success stays, the failure is counted and named, while the round's reads still land. Control: a
// whole round moves last_success and clears the error.
func TestSearchSplitUnreadRoundIsNotASuccess(t *testing.T) {
	gh := splitWorld(t)
	raw := json.RawMessage(twoAuthors)
	w := model.Critic{Name: "gh-cache", Reviewers: testRV}
	at := t0
	pl := Plugin{GH: gh, Now: func() time.Time { return at }}
	req := func() plugin.Request {
		return plugin.Request{Op: plugin.OpRound, Critic: w, Keys: map[string]json.RawMessage{model.GHCacheConfigKey: raw}}
	}
	rep, err := pl.Handle(context.Background(), req())
	if err != nil || rep.Error != "" {
		t.Fatalf("control round: err %v, reply error %q; want a clean round", err, rep.Error)
	}
	w = *rep.Critic
	good := w.Runtime.LastSuccess
	if !good.Equal(t0) || w.Runtime.ConsecutiveFailures != 0 {
		t.Fatalf("control: last_success %s, failures %d; want %s, 0", good, w.Runtime.ConsecutiveFailures, t0)
	}

	failSearch(gh, "repo:example-org/example-repo is:pr is:open author:user-p")
	at = t0.Add(HotEvery)
	rep, err = pl.Handle(context.Background(), req())
	if err != nil {
		t.Fatal(err)
	}
	w = *rep.Critic
	if !w.Runtime.LastSuccess.Equal(good) {
		t.Fatalf("last_success moved to %s on a round with an unread search; want it kept at %s", w.Runtime.LastSuccess, good)
	}
	if w.Runtime.ConsecutiveFailures != 1 || !strings.Contains(w.Runtime.LastError, "author:user-p") || !strings.Contains(rep.Error, "unread") {
		t.Fatalf("failures %d, last_error %q, reply error %q; want 1 and the unread search named", w.Runtime.ConsecutiveFailures, w.Runtime.LastError, rep.Error)
	}
	if len(w.Runtime.GHCache) == 0 {
		t.Fatal("the incomplete round's state was dropped; want its reads kept")
	}

	gh.failGQL = nil
	at = t0.Add(2 * HotEvery)
	rep, err = pl.Handle(context.Background(), req())
	if err != nil || rep.Error != "" {
		t.Fatalf("recovery round: err %v, reply error %q", err, rep.Error)
	}
	w = *rep.Critic
	if !w.Runtime.LastSuccess.Equal(at) || w.Runtime.ConsecutiveFailures != 0 || w.Runtime.LastError != "" {
		t.Fatalf("recovery: last_success %s, failures %d, last_error %q; want %s, 0, empty", w.Runtime.LastSuccess, w.Runtime.ConsecutiveFailures, w.Runtime.LastError, at)
	}
}

// Row "retry once": a search call GitHub times out once is asked again and answers: the round is whole. RED
// before the retry: the search is unread (and before the split, the round failed).
func TestSearchSplitATimedOutCallIsAskedOnceMore(t *testing.T) {
	gh := splitWorld(t)
	c, ttl := cfg(t, twoAuthors)
	r0, _ := round(t, gh, State{}, c, ttl, t0)
	fails := 0
	gh.failGQL = func(q string) error {
		if strings.Contains(q, `author:user-p"`) && fails == 0 {
			fails++
			return errors.New("graphql: Something went wrong while executing your query. This may be the result of a timeout")
		}
		return nil
	}
	r, err := Run(context.Background(), gh, r0.State, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(HotEvery), Children: gh.children, Landed: gh.landed})
	if err != nil || len(r.Unread) != 0 || fails != 1 {
		t.Fatalf("err %v, unread %q, timeouts %d; want a whole round after one timeout", err, r.Unread, fails)
	}
	if e := r.State.Entities[ChildKey(c.Repos[0], 908100)]; e == nil || !e.MarkAt.Equal(t0.Add(HotEvery)) {
		t.Fatalf("908100 = %+v; want read this round (the retried search answered)", e)
	}
}

// Control: a non-timeout error is not asked again (one call).
func TestSearchSplitANonTimeoutIsNotRetried(t *testing.T) {
	gh := splitWorld(t)
	c, ttl := cfg(t, twoAuthors)
	r0, _ := round(t, gh, State{}, c, ttl, t0)
	asked := 0
	gh.failGQL = func(q string) error {
		if strings.Contains(q, `author:user-p"`) {
			asked++
			return errors.New("graphql: Bad credentials")
		}
		return nil
	}
	r, err := Run(context.Background(), gh, r0.State, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(HotEvery), Children: gh.children, Landed: gh.landed})
	if err != nil || len(r.Unread) != 1 || asked != 1 {
		t.Fatalf("err %v, unread %q, asked %d; want the search unread after ONE ask", err, r.Unread, asked)
	}
}

// liveTimeout is gh-cache's live error, verbatim, minus ebac's own "marks read: " prefix: the "error" line of
// `ebac show --critic gh-cache` at 2026-12-07T03:01Z, round 2634 polled 2026-12-07T02:52:28Z.
const liveTimeout = "gh api graphql -f query=<11930 B>: gh: Something went wrong while executing your query on 2026-12-07T02:52:39+00:00. This may be the result of a timeout, or it could be a GitHub bug. Please include `14D9:2167A0:2235CC1:754CC0E:6B161F6C` when reporting this issue."

// Row "live timeout": the verbatim live error is a timeout: the call is asked exactly once more (two asks), and
// answers: the round is whole. RED before the retry: one ask, the search unread (before the split: the round failed).
func TestSearchSplitTheLiveTimeoutIsAskedExactlyOnceMore(t *testing.T) {
	gh := splitWorld(t)
	c, ttl := cfg(t, twoAuthors)
	r0, _ := round(t, gh, State{}, c, ttl, t0)
	asked := 0
	gh.failGQL = func(q string) error {
		if strings.Contains(q, `author:user-p"`) {
			asked++
			if asked == 1 {
				return errors.New(liveTimeout)
			}
		}
		return nil
	}
	r, err := Run(context.Background(), gh, r0.State, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(HotEvery), Children: gh.children, Landed: gh.landed})
	if err != nil || len(r.Unread) != 0 || asked != 2 {
		t.Fatalf("err %v, unread %q, asks %d; want a whole round after exactly one more ask (2 asks)", err, r.Unread, asked)
	}
	// And a call that keeps timing out is asked twice in all, never a third time, then unread.
	asked = 0
	gh.failGQL = func(q string) error {
		if strings.Contains(q, `author:user-p"`) {
			asked++
			return errors.New(liveTimeout)
		}
		return nil
	}
	r, err = Run(context.Background(), gh, r.State, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0.Add(2 * HotEvery), Children: gh.children, Landed: gh.landed})
	if err != nil || len(r.Unread) != 1 || asked != 2 {
		t.Fatalf("err %v, unread %q, asks %d; want the search unread after 2 asks", err, r.Unread, asked)
	}
}
