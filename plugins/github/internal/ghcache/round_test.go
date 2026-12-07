package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
)

// fakeGH answers the queries this package sends from a world of PRs (production-shaped: the captured deep reads),
// counts calls, and fails on demand. Searches answer by their query string.
type fakeGH struct {
	t      *testing.T
	prs    map[string]map[int]*PR    // repo -> n -> PR
	issues map[string]map[int]*Issue // repo -> n -> issue (#45)
	// whole are long review threads' every comment (#45 ours read), by thread id.
	whole   map[string][]Comment
	search  map[string][]int // search query -> numbers (looked up in the search's repo)
	calls   []string         // every GraphQL query
	lsrefs  int
	failGQL func(q string) error
	// #116 thread pages: pageStale answers a page with the fixture's (older) totalCount; pageAliasFail fails that
	// many page aliases with an alias error (the query itself succeeds).
	pageStale     bool
	pageAliasFail int
	failRefs      error
	// The core's side: the children it holds and how many of the last reply's writes landed; failLand is the index
	// of the write that fails to land (-1: none).
	children map[string]string
	landed   int
	failLand int
	// owned, when set, is every child form as landed, passed as Pass.Owned the next round: the core reads every
	// form it holds (internal/poll readOwned). Nil: no form is read (most round tests predate the reads).
	owned map[string]map[string]json.RawMessage
	// caches are the entity forms' cache keys as landed (#71gg D1).
	caches map[string]json.RawMessage
	// searchTotal, when set, is every search's issueCount (a search past SearchFirst).
	searchTotal int
	// #71gg-d3b: searchPages are the follow-up search pages asked ("<query> after:<cursor>"); failSearchPage
	// answers every follow-up page with an alias error.
	searchPages    []string
	failSearchPage bool
	// beforePage, when set, runs once before the first follow-up search page is answered (the search moving
	// between the marks call and its next page).
	beforePage func()
	// wr answers the write path's pre-write reads and mutations (sync_test.go); nil: none expected.
	wr *fakeWrites
}

var (
	searchAliasRe = regexp.MustCompile(`(s\d+): search\(query:"((?:[^"\\]|\\.)*)", type:ISSUE, first:(\d+)(?:, after:"(\d+)")?`)
	repoAliasRe   = regexp.MustCompile(`(r\d+): repository\(owner:"([^"]+)",name:"([^"]+)"\)\{`)
	prAliasRe     = regexp.MustCompile(`p(\d+): pullRequest\(number:(\d+)\)\{(\.\.\.D|number updatedAt)`)
	wholeAliasRe  = regexp.MustCompile(`(t\d+): node\(id:"([^"]+)"\)`)
	threadPageRe  = regexp.MustCompile(`(rt\d+): node\(id:"([^"]+)"\)\{\.\.\. on PullRequest\{reviewThreads\(first:\d+,after:"(\d+)"\)`)
	issueAliasRe  = regexp.MustCompile(`i(\d+): issue\(number:(\d+)\)\{(\.\.\.I|number updatedAt)`)
	eitherAliasRe = regexp.MustCompile(`e(\d+): issueOrPullRequest\(number:(\d+)\)`) // #124
)

// GraphQLPartial answers as GHE does: a missing PR is null data plus a NOT_FOUND error on [rN, pN] (measured on
// example-org/example-repo, 2026-11-20; forge's TestGraphQLPartialKeepsTheAnsweredAliases pins the decoding).
func (f *fakeGH) GraphQLPartial(_ context.Context, q string) (json.RawMessage, []forge.GQLError, error) {
	f.calls = append(f.calls, q)
	if f.failGQL != nil {
		if err := f.failGQL(q); err != nil {
			return nil, nil, err
		}
	}
	if strings.HasPrefix(q, "{ pre: node(") {
		return f.preWrite(q)
	}
	if strings.HasPrefix(q, "{ rt0: node(") { // review-thread pages by cursor (#116)
		out := map[string]any{}
		var errs []forge.GQLError
		for _, m := range threadPageRe.FindAllStringSubmatch(q, -1) {
			pr := f.prByID(m[2])
			after, _ := strconv.Atoi(m[3])
			if pr == nil || after > len(pr.Threads.Nodes) {
				out[m[1]] = nil
				continue
			}
			if f.pageAliasFail > 0 {
				f.pageAliasFail--
				out[m[1]] = nil
				errs = append(errs, forge.GQLError{Type: "INTERNAL", Path: []string{m[1]}, Message: "Something went wrong"})
				continue
			}
			total := len(pr.Threads.Nodes)
			if f.pageStale && pr.Threads.TotalCount > 0 {
				total = pr.Threads.TotalCount
			}
			end := min(after+ThreadPage, len(pr.Threads.Nodes))
			out[m[1]] = map[string]any{"reviewThreads": map[string]any{"totalCount": total,
				"pageInfo": map[string]any{"hasNextPage": end < len(pr.Threads.Nodes), "endCursor": strconv.Itoa(end)},
				"nodes":    pr.Threads.Nodes[after:end]}}
		}
		data, err := json.Marshal(out)
		return data, errs, err
	}
	if strings.HasPrefix(q, "{ t0: node(") {
		out := map[string]any{}
		for _, m := range wholeAliasRe.FindAllStringSubmatch(q, -1) {
			cs, ok := f.whole[m[2]]
			if !ok {
				out[m[1]] = nil
				continue
			}
			out[m[1]] = map[string]any{"comments": map[string]any{"totalCount": len(cs), "nodes": cs[:min(len(cs), 100)]}} // first:100
		}
		data, err := json.Marshal(out)
		return data, nil, err
	}
	var errs []forge.GQLError
	out := map[string]any{}
	for _, m := range searchAliasRe.FindAllStringSubmatch(q, -1) {
		query := strings.ReplaceAll(m[2], `\"`, `"`)
		repo := strings.TrimPrefix(strings.Fields(query)[0], "repo:")
		// #71gg-d3b: GitHub answers one page: first:N after the cursor (here the
		// index of the next PR), with pageInfo.
		first, from := len(f.search[query]), 0
		if m[3] != "" {
			first, _ = strconv.Atoi(m[3])
		}
		if m[4] != "" {
			from, _ = strconv.Atoi(m[4])
			f.searchPages = append(f.searchPages, query+" after:"+m[4])
			if f.beforePage != nil {
				f.beforePage()
				f.beforePage = nil
			}
		}
		if f.failSearchPage && m[4] != "" {
			out[m[1]] = nil
			errs = append(errs, forge.GQLError{Type: "INTERNAL", Path: []string{m[1]}, Message: "Something went wrong"})
			continue
		}
		all := f.search[query]
		to := min(from+first, len(all))
		var nodes []any
		for _, n := range all[min(from, len(all)):to] {
			nodes = append(nodes, markOf(f.prs[repo][n]))
		}
		total := len(all)
		if f.searchTotal > 0 {
			total = f.searchTotal
		}
		out[m[1]] = map[string]any{"issueCount": total, "nodes": nodes,
			"pageInfo": map[string]any{"hasNextPage": to < len(all), "endCursor": strconv.Itoa(to)}}
	}
	locs := repoAliasRe.FindAllStringSubmatchIndex(q, -1)
	for i, loc := range locs {
		alias, repo := q[loc[2]:loc[3]], q[loc[4]:loc[5]]+"/"+q[loc[6]:loc[7]]
		end := len(q)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		prs := map[string]any{}
		for _, m := range prAliasRe.FindAllStringSubmatch(q[loc[1]:end], -1) {
			n, _ := strconv.Atoi(m[2])
			pr := f.prs[repo][n]
			if pr == nil {
				prs["p"+m[1]] = nil
				errs = append(errs, forge.GQLError{Type: "NOT_FOUND", Path: []string{alias, "p" + m[1]},
					Message: "Could not resolve to a PullRequest with the number of " + m[2] + "."})
				continue
			}
			if m[3] == "...D" {
				prs["p"+m[1]] = firstThreadPage(pr) // GitHub answers reviewThreads(first:50) (#116)
				if f.wr != nil && f.wr.staleDeep[n] != nil {
					prs["p"+m[1]] = f.wr.staleDeep[n] // the cache's answer lags GitHub (sync_test.go)
				}
			} else {
				prs["p"+m[1]] = markOf(pr)
			}
		}
		for _, m := range issueAliasRe.FindAllStringSubmatch(q[loc[1]:end], -1) {
			n, _ := strconv.Atoi(m[2])
			is := f.issues[repo][n]
			if is == nil {
				prs["i"+m[1]] = nil
				errs = append(errs, forge.GQLError{Type: "NOT_FOUND", Path: []string{alias, "i" + m[1]},
					Message: "Could not resolve to an Issue with the number of " + m[2] + "."})
				continue
			}
			if m[3] == "...I" {
				prs["i"+m[1]] = is
			} else {
				prs["i"+m[1]] = map[string]any{"number": is.Number, "updatedAt": is.UpdatedAt, "state": is.State,
					"comments": map[string]any{"totalCount": is.Comments.TotalCount}}
			}
		}
		for _, m := range eitherAliasRe.FindAllStringSubmatch(q[loc[1]:end], -1) {
			n, _ := strconv.Atoi(m[2])
			switch pr, is := f.prs[repo][n], f.issues[repo][n]; {
			case pr != nil:
				mk := markOf(pr)
				mk["__typename"] = "PullRequest"
				prs["e"+m[1]] = mk
			case is != nil:
				prs["e"+m[1]] = map[string]any{"__typename": "Issue", "number": is.Number, "updatedAt": is.UpdatedAt, "istate": is.State,
					"comments": map[string]any{"totalCount": is.Comments.TotalCount}}
			default:
				prs["e"+m[1]] = nil
				errs = append(errs, forge.GQLError{Type: "NOT_FOUND", Path: []string{alias, "e" + m[1]},
					Message: "Could not resolve to an issue or pull request with the number of " + m[2] + "."})
			}
		}
		out[alias] = prs
	}
	data, err := json.Marshal(out)
	return data, errs, err
}

func markOf(pr *PR) map[string]any {
	m := pr.Mark()
	var counts any = map[string]any{}
	if len(pr.Commits.Nodes) > 0 && pr.Commits.Nodes[0].Commit.Rollup != nil {
		counts = pr.Commits.Nodes[0].Commit.Rollup.Contexts.Counts
	}
	return map[string]any{"number": pr.Number, "updatedAt": m.UpdatedAt, "headRefOid": m.Head, "state": m.State, "isDraft": m.Draft,
		"mergeable": pr.Mergeable, "mergeStateStatus": pr.MergeSt,
		"commits": map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"statusCheckRollup": map[string]any{"state": m.Rollup, "contexts": counts}}}}}}
}

func (f *fakeGH) PullHeads(_ context.Context, repo string, prs []int) (map[int]string, error) {
	f.lsrefs++
	if f.failRefs != nil {
		return nil, f.failRefs
	}
	out := map[int]string{}
	for _, n := range prs {
		if pr := f.prs[repo][n]; pr != nil {
			out[n] = pr.Head
		}
	}
	return out, nil
}

func (f *fakeGH) Spent() forge.Spend {
	return forge.Spend{All: len(f.calls) + f.lsrefs, Calls: len(f.calls), Points: len(f.calls), Remaining: 4000}
}

// world: three fixture PRs in example-org/example-repo, numbers kept; search author:user-o answers 903800 and 905200.
func world(t *testing.T) *fakeGH {
	prs := fixturePRs(t)
	// 903800 was merged at the capture: open it again here so both search hits are live PRs.
	prs[903800].State, prs[903800].Mergeable, prs[903800].MergeSt = "OPEN", "MERGEABLE", "BLOCKED"
	w := &fakeGH{t: t, failLand: -1, children: map[string]string{}, prs: map[string]map[int]*PR{"example-org/example-repo": {903800: prs[903800], 905200: prs[905200], 908100: prs[908100]}},
		search: map[string][]int{"repo:example-org/example-repo is:pr is:open author:user-o": {903800, 905200}}}
	return w
}

func cfg(t *testing.T, raw string) (*Config, time.Duration) {
	t.Helper()
	c, ttl, err := ParseConfig(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c, ttl
}

var t0 = time.Date(2026, 11, 20, 4, 0, 0, 0, time.UTC)

// roundSchemas are the PR body schemas round() passes (nil: none, every round fixture's default); a test that
// needs merge rules sets it and restores it (#71gg D4).
var roundSchemas map[string]json.RawMessage

func round(t *testing.T, gh *fakeGH, st State, c *Config, ttl time.Duration, at time.Time) (Result, int) {
	t.Helper()
	before := len(gh.calls)
	kids := map[string]string{}
	for k, v := range gh.children {
		kids[k] = v
	}
	var owned map[string]map[string]json.RawMessage
	if gh.owned != nil {
		owned = map[string]map[string]json.RawMessage{}
		for k := range kids {
			owned[k] = maps.Clone(gh.owned[k])
			if owned[k] == nil {
				owned[k] = map[string]json.RawMessage{}
			}
		}
	}
	r, err := Run(context.Background(), gh, st, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: at, Children: kids, Landed: gh.landed, Schemas: roundSchemas, Owned: owned})
	if err != nil {
		t.Fatalf("round at %s: %v", at, err)
	}
	// The core lands the writes in order and stops at the first failure (landForms); a refused reply (past
	// MaxChildren) lands nothing.
	minted := len(gh.children)
	for _, f := range r.Forms {
		if _, ok := gh.children[f.Key]; f.Retire && ok {
			minted--
		} else if !f.Retire && !ok {
			minted++
		}
	}
	if minted > 100 {
		t.Fatalf("round at %s: %d children: the core would refuse the reply", at, minted)
	}
	gh.landed = 0
	for i, f := range r.Forms {
		if i == gh.failLand {
			break
		}
		if f.Retire {
			delete(gh.children, f.Key)
			delete(gh.owned, f.Key)
		} else {
			gh.children[f.Key] = "@" + f.Key
			if gh.owned != nil {
				if gh.owned[f.Key] == nil {
					gh.owned[f.Key] = map[string]json.RawMessage{}
				}
				for k, v := range f.Set {
					gh.owned[f.Key][k] = v
				}
			}
		}
		if c, ok := f.Set["cache"]; ok {
			if gh.caches == nil {
				gh.caches = map[string]json.RawMessage{}
			}
			gh.caches[f.Key] = storeReencode(c)
		}
		gh.landed++
	}
	// Each round's state goes through JSON, as the core stores it; each entity's bookkeeping is read back from its
	// form's cache, as the next round reads it (#71gg D1).
	var back State
	if err := json.Unmarshal(mustJSON(r.State), &back); err != nil {
		t.Fatal(err)
	}
	landedCaches := map[string]map[string]json.RawMessage{}
	for k := range gh.children {
		landedCaches[k] = map[string]json.RawMessage{"cache": gh.caches[k]}
	}
	if h := hydrate(Pass{Reviewers: testRV, Children: gh.children, Owned: landedCaches}, back.Entities, func(string, ...any) {}); len(h.lost) > 0 {
		t.Fatalf("round at %s: a cache written does not read back: %v", at, h.lost)
	}
	r.State = back
	return r, len(gh.calls) - before
}

func keys(r Result) string {
	var ks []string
	for _, f := range r.Forms {
		if f.Retire {
			ks = append(ks, "retire:"+f.Key)
		} else {
			ks = append(ks, f.Key)
		}
	}
	return strings.Join(ks, ",")
}

const hotAuthor = `{"repos":["example-org/example-repo"],"rules":[{"author":["user-o"]}]}`

// The round's cost shape on one hot rule: the first round is one marks call and one deep call writing both PRs; a
// round inside the tier reads ls-refs only (0 GraphQL); the next due round is one marks call and nothing deep when no
// mark moved. RED if the tier gate goes (calls at +1 min) or deep-on-move goes (a deep read at +5 min).
func TestRoundReadsDeepOnlyOnMove(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	r, calls := round(t, gh, State{}, c, ttl, t0)
	if calls != 2 || keys(r) != "example-repo-pr-903800,example-repo-pr-905200" {
		t.Fatalf("first round: %d calls, writes %q; want 2, both", calls, keys(r))
	}
	f := r.Forms[0]
	var g GH
	if err := json.Unmarshal(f.Set["gh"], &g); err != nil || g.Number != 903800 || g.Head != "592cbeae4671d353d85e5435eb8d372a7ed3056a" || g.Author != "user-o" {
		t.Fatalf("gh: %+v %v", g, err)
	}
	if len(f.Set) != 4 || f.Set["parsed"] == nil || f.Set["sync"] == nil || f.Set["cache"] == nil { // cache: #71gg D1
		t.Fatalf("form keys: %v", f.Set)
	}
	if tr := r.Track["example-org/example-repo#903800"]; tr != (Track{Form: "example-repo-pr-903800", Rule: 0, Tier: "hot", Since: "2026-11-20T04:00:00Z", State: "OPEN"}) {
		t.Fatalf("track: %+v", tr)
	}
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	if calls != 0 || len(r.Forms) != 0 {
		t.Fatalf("inside the tier: %d calls, writes %q; want 0, none", calls, keys(r))
	}
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 || len(r.Forms) != 0 || !strings.Contains(gh.calls[len(gh.calls)-2], "s0: search(") {
		t.Fatalf("due, nothing moved: %d calls, writes %q; want 2 (the search, then the marks), none", calls, keys(r))
	}
	// One PR's updatedAt moves: one marks call, one deep read of that PR only, one write.
	gh.prs["example-org/example-repo"][905200].UpdatedAt = "2026-11-20T04:09:00Z"
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	last := gh.calls[len(gh.calls)-1]
	if calls != 3 || keys(r) != "example-repo-pr-905200" || !strings.Contains(last, "p905200: pullRequest(number:905200){...D}") || strings.Contains(last, "p903800") { // search, marks, deep
		t.Fatalf("one moved: %d calls, writes %q, deep %q", calls, keys(r), last[:120])
	}
}

// The boundary: a hot PR is due at exactly HotEvery (5 min), not a millisecond before. RED if HotEvery changes.
func TestHotTierIsFiveMinutes(t *testing.T) {
	if HotEvery != 5*time.Minute || WarmEvery != 30*time.Minute || ColdEvery != 6*time.Hour {
		t.Fatalf("tiers %v %v %v", HotEvery, WarmEvery, ColdEvery)
	}
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(5*time.Minute-time.Millisecond))
	if calls != 0 {
		t.Fatalf("1 ms early: %d calls", calls)
	}
	if _, calls := round(t, gh, r.State, c, ttl, t0.Add(5*time.Minute)); calls != 2 { // the search + the marks
		t.Fatalf("at 5 min: %d calls", calls)
	}
}

// A warm rule searches every 30 min, not every 5. RED if the search ignores the rule's tier.
func TestWarmRuleSearchesEveryThirtyMinutes(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, `{"repos":["example-org/example-repo"],"rules":[{"author":["user-o"],"tier":"warm"}]}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if r.Track["example-org/example-repo#905200"].Tier != "warm" {
		t.Fatalf("tier: %+v", r.Track)
	}
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(29*time.Minute))
	if calls != 0 {
		t.Fatalf("29 min: %d calls", calls)
	}
	if _, calls := round(t, gh, r.State, c, ttl, t0.Add(30*time.Minute)); calls != 2 { // the search + the marks
		t.Fatalf("30 min: %d calls", calls)
	}
}

// A head that moves between marks reads is read in full on the next round, from ls-refs alone (no marks call). RED if
// the ls-refs step goes (0 calls until the tier is due).
func TestAMovedHeadIsReadAtOnce(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	gh.prs["example-org/example-repo"][903800].Head = "1111111111111111111111111111111111111111"
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(time.Minute))
	if calls != 1 || keys(r) != "example-repo-pr-903800" || !strings.Contains(gh.calls[len(gh.calls)-1], "...D") {
		t.Fatalf("moved head: %d calls, writes %q", calls, keys(r))
	}
	// ls-refs failing is not a failed round: the marks decide.
	gh.failRefs = fmt.Errorf("HTTP 502")
	gh.prs["example-org/example-repo"][903800].Head = "2222222222222222222222222222222222222222"
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(2*time.Minute))
	if calls != 0 || !strings.Contains(strings.Join(r.Log, "\n"), "ls-refs example-org/example-repo: HTTP 502 (marks decide this round)") {
		t.Fatalf("ls-refs down: %d calls, log %q", calls, r.Log)
	}
}

// A merged PR leaves the search; its next due marks read shows MERGED and it is read once more, kept ClosedTTL
// (config ttl.closed), then retired and dropped from track. RED if the retire or the TTL goes.
func TestAMergedPRRetiresAfterTheTTL(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, `{"repos":["example-org/example-repo"],"rules":[{"author":["user-o"]}],"ttl":{"closed":"1h"}}`)
	if ttl != time.Hour {
		t.Fatalf("ttl %v", ttl)
	}
	r, _ := round(t, gh, State{}, c, ttl, t0)
	gh.prs["example-org/example-repo"][905200].State = "MERGED"
	gh.search["repo:example-org/example-repo is:pr is:open author:user-o"] = []int{903800}
	at := t0.Add(HotEvery)
	r, calls := round(t, gh, r.State, c, ttl, at)
	if calls != 3 || keys(r) != "example-repo-pr-905200" || r.Track["example-org/example-repo#905200"].State != "MERGED" {
		t.Fatalf("merge seen: %d calls, writes %q, track %+v", calls, keys(r), r.Track["example-org/example-repo#905200"])
	}
	r, _ = round(t, gh, r.State, c, ttl, at.Add(time.Hour-time.Second))
	if _, ok := r.Track["example-org/example-repo#905200"]; !ok || len(r.Forms) != 0 {
		t.Fatalf("1 s before the ttl: track %v, writes %q", r.Track, keys(r))
	}
	r, _ = round(t, gh, r.State, c, ttl, at.Add(time.Hour))
	if keys(r) != "retire:example-repo-pr-905200" {
		t.Fatalf("at the ttl: writes %q", keys(r))
	}
	if _, ok := r.Track["example-org/example-repo#905200"]; ok || r.State.Entities["example-repo-pr-905200"] != nil {
		t.Fatal("retired PR still tracked")
	}
}

// An open PR no longer matching any rule is UNTRACKED, kept the TTL, then retired; it is not read deep again.
func TestAnUnmatchedPRIsUntrackedThenRetired(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, `{"repos":["example-org/example-repo"],"rules":[{"author":["user-o"]}],"ttl":{"closed":"10m"}}`)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	gh.search["repo:example-org/example-repo is:pr is:open author:user-o"] = []int{903800}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if got := r.Track["example-org/example-repo#905200"].State; got != "UNTRACKED" || len(r.Forms) != 0 {
		t.Fatalf("untracked: %q, writes %q", got, keys(r))
	}
	r, _ = round(t, gh, r.State, c, ttl, t0.Add(HotEvery+10*time.Minute))
	if keys(r) != "retire:example-repo-pr-905200" {
		t.Fatalf("retire: %q", keys(r))
	}
}

// Explicit PR numbers are tracked without a search alias, through the marks query. RED if rule.prs is ignored.
func TestExplicitPRsAreTracked(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, `{"repos":["example-org/example-repo"],"rules":[{"repo":"example-org/example-repo","prs":[908100],"tier":"cold"}]}`)
	r, calls := round(t, gh, State{}, c, ttl, t0)
	if calls != 2 || keys(r) != "example-repo-pr-908100" || r.Track["example-org/example-repo#908100"].Tier != "cold" {
		t.Fatalf("explicit: %d calls, writes %q, track %+v", calls, keys(r), r.Track)
	}
	if strings.Contains(gh.calls[0], "search(") {
		t.Fatalf("an explicit-only config searched: %s", gh.calls[0])
	}
	if _, calls := round(t, gh, r.State, c, ttl, t0.Add(ColdEvery-time.Second)); calls != 0 {
		t.Fatalf("cold, 1 s early: %d calls", calls)
	}
}

// The marks carry mergeability: a PR at UNKNOWN costs no deep read while GitHub keeps answering UNKNOWN, and the
// round GitHub settles it the form takes the computed values from the mark, still without a deep read (#71gg D4b).
// RED if the marks lose mergeable (the settling never reaches the form: no write) or UNKNOWN re-reads every round
// (the unchanged round costs 2 calls).
func TestASettlingMergeabilityMovesTheMark(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][903800]
	pr.Mergeable, pr.MergeSt = "UNKNOWN", "UNKNOWN"
	r, _ := round(t, gh, State{}, c, ttl, t0)
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 || len(r.Forms) != 0 {
		t.Fatalf("still UNKNOWN: %d calls, writes %q; want 2 (the search, the marks), none", calls, keys(r))
	}
	pr.Mergeable, pr.MergeSt = "MERGEABLE", "BLOCKED"
	r, calls = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if calls != 2 || keys(r) != ChildKey(c.Repos[0], 903800) {
		t.Fatalf("settled: %d calls, writes %q; want 2 (the search, the marks), the PR", calls, keys(r))
	}
	var g GH
	_ = json.Unmarshal(r.Forms[0].Set["gh"], &g)
	if g.Mergeable != "MERGEABLE" || g.MergeState != "BLOCKED" {
		t.Fatalf("form %q %q", g.Mergeable, g.MergeState)
	}
}

// A base move: the base moves and GitHub's mergeability turns CONFLICTING/DIRTY with no head move and no updatedAt
// move; the next due marks read sees it and writes it into the form from the mark, with no deep read (#71gg D4b).
// RED if mergeability leaves the mark (no write).
func TestAMergeabilityMoveWithNoHeadMoveIsWrittenFromTheMark(t *testing.T) {
	gh := world(t)
	gh.owned = map[string]map[string]json.RawMessage{}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	pr := gh.prs[c.Repos[0]][905200]
	pr.Mergeable, pr.MergeSt = "CONFLICTING", "DIRTY"
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 || keys(r) != ChildKey(c.Repos[0], 905200) {
		t.Fatalf("%d calls, writes %q; want 2 (the search, the marks), the PR", calls, keys(r))
	}
}

// A pipeline flips (one check run QUEUED -> SUCCESS) while the rollup stays PENDING: the counts digest in the mark
// moves and the PR is read deep (the shadow run saw such checks stale for hours). RED if the counts leave the mark.
func TestACheckFlipUnderTheSameRollupIsRead(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][905200]
	roll := pr.Commits.Nodes[0].Commit.Rollup
	if roll == nil {
		t.Fatal("fixture: no rollup")
	}
	roll.Contexts.Counts = Counts{Runs: []StateCount{{"QUEUED", 1}, {"SUCCESS", 4}}, Statuses: []StateCount{{"SUCCESS", 2}}}
	r, _ := round(t, gh, State{}, c, ttl, t0)
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 { // the search + the marks
		t.Fatalf("unchanged: %d calls", calls)
	}
	roll.Contexts.Counts = Counts{Runs: []StateCount{{"QUEUED", 0}, {"SUCCESS", 5}}, Statuses: []StateCount{{"SUCCESS", 2}}}
	_, calls = round(t, gh, r.State, c, ttl, t0.Add(2*HotEvery))
	if last := gh.calls[len(gh.calls)-1]; calls != 3 || !strings.Contains(last, "p905200: pullRequest(number:905200){...D}") || strings.Contains(last, "p903800") {
		t.Fatalf("flipped: %d calls, want 3: the search, the marks and a deep read of the PR alone", calls)
	}
}

// The digest is the non-zero states, kind-prefixed and sorted; zero counts and order do not move it. Literal oracle.
func TestCountsDigest(t *testing.T) {
	c := Counts{Runs: []StateCount{{"SUCCESS", 4}, {"FAILURE", 0}, {"QUEUED", 1}}, Statuses: []StateCount{{"PENDING", 2}}}
	if got := c.Digest(); got != "run:QUEUED=1,run:SUCCESS=4,status:PENDING=2" {
		t.Fatalf("%q", got)
	}
	if got := (Counts{}).Digest(); got != "" {
		t.Fatalf("empty: %q", got)
	}
}

// The backoff: a PR GitHub keeps at UNKNOWN is read deep at most every UnknownEvery (1 h), never every round
// and never not at all. Rounds every HotEvery for 70 min: deep reads at 0 and 60 min only. RED if the backoff goes
// (never re-read: 0 deep after the first) or re-reads every round (deep at 5 min), or UnknownEvery changes.
func TestAStuckUnknownIsReadHourly(t *testing.T) {
	if UnknownEvery != time.Hour {
		t.Fatalf("UnknownEvery %v", UnknownEvery)
	}
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	pr := gh.prs[c.Repos[0]][903800]
	pr.Mergeable, pr.MergeSt = "UNKNOWN", "UNKNOWN"
	st := State{}
	var deepAt []time.Duration
	for at := time.Duration(0); at <= 70*time.Minute; at += HotEvery {
		before := len(gh.calls)
		r, _ := round(t, gh, st, c, ttl, t0.Add(at))
		st = r.State
		for _, q := range gh.calls[before:] {
			if strings.Contains(q, "p903800: pullRequest(number:903800){...D}") {
				deepAt = append(deepAt, at)
			}
		}
	}
	if fmt.Sprint(deepAt) != "[0s 1h0m0s]" {
		t.Fatalf("deep reads of the stuck PR at %v, want [0s 1h0m0s]", deepAt)
	}
}

// A failed search (search-split: its own call) leaves the round unread and writes nothing; a failed deep read is
// logged and the PR is read again next round (its mark did not advance).
func TestFailedReads(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	gh.failGQL = func(q string) error {
		if strings.Contains(q, "search(") {
			return fmt.Errorf("graphql: API rate limit exceeded")
		}
		return nil
	}
	r0, err := Run(context.Background(), gh, State{}, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0})
	if err != nil || len(r0.Unread) != 1 || !strings.Contains(r0.Unread[0], "API rate limit exceeded") || len(r0.Forms) != 0 {
		t.Fatalf("search failure: err %v, unread %q, writes %d; want the search unread, nothing written", err, r0.Unread, len(r0.Forms))
	}
	gh.failGQL = func(q string) error {
		if strings.Contains(q, "...D") {
			return fmt.Errorf("HTTP 502")
		}
		return nil
	}
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if len(r.Forms) != 0 || !strings.Contains(strings.Join(r.Log, "\n"), "deep read of 2 PR(s): HTTP 502 (read again next round)") {
		t.Fatalf("deep failure: writes %q log %q", keys(r), r.Log)
	}
	gh.failGQL = nil
	r, calls := round(t, gh, r.State, c, ttl, t0.Add(HotEvery))
	if calls != 2 || keys(r) != "example-repo-pr-903800,example-repo-pr-905200" { // the search and the deep read (a PR to read again is not asked its mark)
		t.Fatalf("retry: %d calls, writes %q", calls, keys(r))
	}
}

// More PRs than DeepBatch (10) are read in batches of 10: 11 moved PRs are two deep calls. RED if DeepBatch changes.
func TestDeepReadsBatchTen(t *testing.T) {
	if DeepBatch != 10 {
		t.Fatalf("DeepBatch %d", DeepBatch)
	}
	gh := world(t)
	base := gh.prs["example-org/example-repo"][905200]
	var ns []int
	for i := 1; i <= 11; i++ {
		pr := *base
		pr.Number = 200000 + i
		gh.prs["example-org/example-repo"][pr.Number] = &pr
		ns = append(ns, pr.Number)
	}
	gh.search["repo:example-org/example-repo is:pr is:open author:user-o"] = ns
	c, ttl := cfg(t, hotAuthor)
	r, calls := round(t, gh, State{}, c, ttl, t0)
	if calls != 3 || len(r.Forms) != 11 {
		t.Fatalf("11 PRs: %d calls (want 1 marks + 2 deep), %d writes", calls, len(r.Forms))
	}
}

// An entity form stays within MaxForm (16 KB): a PR whose threads alone exceed it has them trimmed, named in
// sync.trimmed. RED if the trim goes (the write is over 16 KB) or MaxForm changes.
func TestFormSizeCap(t *testing.T) {
	if MaxForm != 16384 {
		t.Fatalf("MaxForm %d", MaxForm)
	}
	gh := world(t)
	pr := gh.prs["example-org/example-repo"][905200]
	big := *pr
	big.Threads.Nodes = nil
	for i := 0; i < 200; i++ {
		big.Threads.Nodes = append(big.Threads.Nodes, pr.Threads.Nodes[0])
		big.Threads.Nodes[i].ID = fmt.Sprintf("PRRT_%0120d", i)
	}
	big.Threads.TotalCount = 200
	if big.ID == "" {
		big.ID = "PR_kwSYNTH905200" // the paging query names the PR by node id
	}
	gh.prs["example-org/example-repo"][905200] = &big
	old := MaxThreadBytes
	MaxThreadBytes = 1 << 30 // #116: all 200 are paged in (the deep read returns the first 50), so the trim is what bounds
	defer func() { MaxThreadBytes = old }()
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	for _, f := range r.Forms {
		n := len(f.Set["gh"]) + len(f.Set["parsed"]) + len(f.Set["sync"])
		if n > MaxForm {
			t.Errorf("%s: %d bytes", f.Key, n)
		}
		// #45: the texts go first (the body's text is cut before the threads go), each trim named only when it cut;
		// #116: thread paths, then resolved threads, before open ones.
		if strings.HasSuffix(f.Key, fmt.Sprintf("-pr-%d", pr.Number)) && !strings.Contains(string(f.Set["sync"]), `"trimmed":["body.text","threads.paths",`) {
			t.Errorf("trim not named: %s", f.Set["sync"])
		}
	}
}

// Config: one rejecting row per check, and the accepting shape. RED if a check goes.
func TestParseConfig(t *testing.T) {
	if _, ttl, err := ParseConfig(json.RawMessage(hotAuthor)); err != nil || ttl != 24*time.Hour {
		t.Fatalf("valid: %v %v", ttl, err)
	}
	for _, c := range []struct{ desc, raw, want string }{
		{"absent", ``, "config: absent (want {repos, rules})"},
		{"null", `null`, "config: absent (want {repos, rules})"},
		{"unknown field", `{"repos":["a/b"],"rules":[{"repo":"a/b","prs":[1]}],"x":1}`, `config: json: unknown field "x"`},
		{"no repos", `{"repos":[],"rules":[{"repo":"a/b","prs":[1]}]}`, "config: no repos"},
		{"repo not owner/name", `{"repos":["widget"],"rules":[{"repo":"a/b","prs":[1]}]}`, `config: repo "widget" is not owner/name`},
		{"repo injection", `{"repos":["a/b\" x"],"rules":[{"repo":"a/b","prs":[1]}]}`, `config: repo "a/b\" x" is not owner/name`},
		{"same name part", `{"repos":["a/x","b/X"],"rules":[{"repo":"a/b","prs":[1]}]}`, `config: repos a/x and b/X share the form name part "x"`},
		{"no rules", `{"repos":["a/b"],"rules":[]}`, "config: 0 rules (want 1-10)"},
		{"11 rules", `{"repos":["a/b"],"rules":[` + strings.Repeat(`{"repo":"a/b","prs":[1]},`, 10) + `{"repo":"a/b","prs":[1]}]}`, "config: 11 rules (want 1-10)"},
		{"empty rule", `{"repos":["a/b"],"rules":[{"tier":"hot"}]}`, "config: rule 0 selects nothing"},
		{"bad tier", `{"repos":["a/b"],"rules":[{"repo":"a/b","prs":[1],"tier":"lukewarm"}]}`, `config: rule 0: tier "lukewarm" (want front, hot, warm or cold)`},
		{"bad author", `{"repos":["a/b"],"rules":[{"author":["a b"]}]}`, `config: rule 0: author "a b" is not a login`},
		{"quote in label", `{"repos":["a/b"],"rules":[{"label":["x\"y"]}]}`, `config: rule 0: term "x\"y" (1-100 bytes, no quote, backslash or newline)`},
		{"101-byte tag", `{"repos":["a/b"],"rules":[{"title_tag":["` + strings.Repeat("t", 101) + `"]}]}`, `config: rule 0: term "` + strings.Repeat("t", 101) + `" (1-100 bytes, no quote, backslash or newline)`},
		{"pr 0", `{"repos":["a/b"],"rules":[{"repo":"a/b","prs":[0]}]}`, "config: rule 0: pr 0"},
		{"rule repo not in repos", `{"repos":["a/b"],"rules":[{"repo":"a/c","prs":[1]}]}`, `config: rule 0: repo "a/c" is not in repos`},
		{"prs without a repo", `{"repos":["a/b"],"rules":[{"prs":[1]}]}`, "config: rule 0: prs need a repo"},
		{"a repo giving no child key", `{"repos":["example-org/.github"],"rules":[{"author":["a"]}]}`, `config: repo example-org/.github gives child key "-github-pr-9999999999", not [a-z0-9][a-z0-9-], 1-100`},
		{"max over the core's MaxChildren", `{"repos":["a/b"],"rules":[{"author":["a"]}],"max":` + itoa(model.MaxChildren+1) + `}`, "config: max " + itoa(model.MaxChildren+1) + " (want 1-" + itoa(model.MaxChildren) + ")"},
		{"max negative", `{"repos":["a/b"],"rules":[{"author":["a"]}],"max":-1}`, "config: max -1 (want 1-" + itoa(model.MaxChildren) + ")"},
		{"bad ttl", `{"repos":["a/b"],"rules":[{"repo":"a/b","prs":[1]}],"ttl":{"closed":"-1h"}}`, `config: ttl.closed "-1h" is not a positive duration`},
	} {
		_, _, err := ParseConfig(json.RawMessage(c.raw))
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", c.desc, err, c.want)
		}
	}
	if c, _, _ := ParseConfig(json.RawMessage(hotAuthor)); c.Max != 80 {
		t.Fatalf("default max %d, want 80", c.Max)
	}
	if c, _, err := ParseConfig(json.RawMessage(`{"repos":["a/b"],"rules":[{"author":["a"]}],"max":90}`)); err != nil || c.Max != 90 {
		t.Fatalf("max 90: %v", err)
	}
	// The cap and a 100-byte term are accepted.
	ok := `{"repos":["a/b"],"rules":[` + strings.Repeat(`{"repo":"a/b","prs":[1]},`, 9) + `{"title_tag":["` + strings.Repeat("t", 100) + `"]}]}`
	if _, _, err := ParseConfig(json.RawMessage(ok)); err != nil {
		t.Fatalf("10 rules, 100-byte tag: %v", err)
	}
}

// The search aliases: one per author (search ANDs author:), one OR-ed per label set and per title-tag set, quoted
// for GraphQL. RED if two authors share one alias (GitHub would answer neither's PRs alone).
func TestSearches(t *testing.T) {
	c, _ := cfg(t, `{"repos":["example-org/example-repo"],"rules":[{"author":["a","b"],"label":["x y","z"],"title_tag":["[Effort"]}]}`)
	var got []string
	for _, s := range Searches(c) {
		got = append(got, s.Alias+"="+s.Query)
	}
	want := `s0=repo:example-org/example-repo is:pr is:open author:a|s1=repo:example-org/example-repo is:pr is:open author:b|` +
		`s2=repo:example-org/example-repo is:pr is:open label:\"x y\",\"z\"|s3=repo:example-org/example-repo is:pr is:open in:title \"[Effort\"`
	if strings.Join(got, "|") != want {
		t.Fatalf("searches:\n got  %s\n want %s", strings.Join(got, "|"), want)
	}
}

// firstThreadPage is pr as the deep read's reviewThreads(first:50) returns it: the oldest 50 threads, the true total,
// and a cursor when more remain (#116). The fake's cursor is the index of the next thread.
func firstThreadPage(pr *PR) *PR {
	if len(pr.Threads.Nodes) <= ThreadPage {
		return pr
	}
	c := *pr
	if c.Threads.TotalCount == 0 {
		c.Threads.TotalCount = len(pr.Threads.Nodes) // a fixture may set an older count (a thread born after it)
	}
	c.Threads.Nodes = pr.Threads.Nodes[:ThreadPage]
	c.Threads.PageInfo = threadPaging{HasNext: true, End: strconv.Itoa(ThreadPage)}
	return &c
}

func (f *fakeGH) prByID(id string) *PR {
	for _, prs := range f.prs {
		for _, pr := range prs {
			if pr.ID == id {
				return pr
			}
		}
	}
	return nil
}
