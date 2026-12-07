package ghcache

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"
)

func (rd *roundRun) fetch() error {
	rd.pullHeads()
	rd.planSearch()
	rd.enrolListed()
	rd.dueMarks()
	rd.marks = map[string]Mark{}
	rd.missing = map[string]bool{}
	rd.unresolved = map[string]int{}
	rd.complete = true
	if rd.doSearch || len(rd.due) > 0 {
		return rd.readMarks()
	}
	return nil
}

// pullHeads reads pull heads over ls-refs, every round, 0 quota: a moved head
// is read in full now, whatever its tier.
func (rd *roundRun) pullHeads() {
	ents := rd.ents
	rd.headMoved = map[string]bool{}
	var open []Ref
	for _, e := range ents {
		if !e.ended() && e.Kind != KindIssue && !rd.wakeOnly { // ls-refs knows pull heads only
			open = append(open, refOf(e))
		}
	}
	repos, byR := byRepo(open)
	for _, repo := range repos {
		heads, err := rd.gh.PullHeads(rd.ctx, repo, byR[repo])
		if err != nil {
			rd.logf("ls-refs %s: %v (marks decide this round)", repo, err)
			continue
		}
		for _, n := range byR[repo] {
			e := ents[ChildKey(repo, n)]
			if h, ok := heads[n]; ok && h != e.Mark.Head {
				rd.headMoved[ChildKey(repo, n)] = true
			}
		}
	}
}

// planSearch: one marks read, the searches when the fastest rule is due, and
// the due tracked PRs the searches do not answer (warm, cold, explicit, ended
// or no longer matching).
func (rd *roundRun) planSearch() {
	p := rd.p
	fastest := ColdEvery
	for _, rl := range p.Config.Rules {
		if d, _ := Every(rl.Tier); d < fastest {
			fastest = d
		}
	}
	// The searches find NEW PRs; they never run faster than the hot tier: a
	// front rule's PRs are read by alias every tick, its search every 5 min (#107).
	searchEvery := max(fastest, HotEvery)
	rd.searches = Searches(p.Config)
	rd.doSearch = !rd.wakeOnly && len(rd.searches) > 0 && !rd.now.Before(rd.r.State.SearchAt.Add(searchEvery))
	rd.inSearch = map[string]bool{}
	rd.matched = map[string]int{}
	rd.by = map[string]map[string]bool{}
	rd.mine = map[string]bool{}
}

func (rd *roundRun) enrolListed() {
	ents, now, explicit := rd.ents, rd.now, map[string]int{}
	rd.explicit = explicit
	for i, rl := range rd.p.Config.Rules {
		for _, n := range rl.PRs {
			k := ChildKey(rl.Repo, n)
			if ik := IssueKey(rl.Repo, n); ents[k] == nil && ents[ik] != nil {
				k = ik // resolved as an issue (#124)
			}
			if _, ok := explicit[k]; !ok {
				explicit[k] = i
			}
			if ents[k] == nil {
				ents[k] = &Entity{Repo: rl.Repo, N: n, Rule: i, Tier: tierOr(rl.Tier), Since: now}
			}
		}
		for _, n := range rl.Issues {
			k := IssueKey(rl.Repo, n)
			if pk := ChildKey(rl.Repo, n); ents[k] == nil && ents[pk] != nil {
				k = pk // resolved as a PR (#124)
			}
			if _, ok := explicit[k]; !ok {
				explicit[k] = i
			}
			if ents[k] == nil {
				ents[k] = &Entity{Kind: KindIssue, Repo: rl.Repo, N: n, Rule: i, Tier: tierOr(rl.Tier), Since: now}
			}
		}
	}
	for k, ref := range rd.r.State.OurIssues {
		if ents[k] == nil {
			ents[k] = &Entity{Kind: KindIssue, Repo: ref.Repo, N: ref.N, Tier: OursIssueTier, Since: now, Seen: now}
		}
	}
}

func (rd *roundRun) dueMarks() {
	now := rd.now
	for k, e := range rd.ents {
		every, _ := Every(e.Tier)
		if e.ended() || !e.EndedAt.IsZero() {
			every = ColdEvery // closed, merged or no longer matching: only its end is news
		}
		// A searched PR is asked by its alias too (the same call): one that
		// left the search shows why (merged, closed) in this very round.
		if !rd.wakeOnly && !rd.headMoved[k] && (e.MarkAt.IsZero() || !now.Before(e.MarkAt.Add(every))) {
			ref := refOf(e)
			_, ref.Either = rd.explicit[k] // a listed number resolves as what it is (#124)
			rd.due = append(rd.due, ref)
		}
	}
	if !rd.wakeOnly {
		// #71gg: an idle issue of ours is asked its mark (one node) at most once
		// per IdleIssueEvery (#71gg D4b: it was asked every round): it comes
		// back when it moves.
		for k, ii := range rd.r.State.IdleIssues {
			if rd.ents[k] == nil && (ii.MarkAt.IsZero() || !now.Before(ii.MarkAt.Add(IdleIssueEvery))) {
				rd.due = append(rd.due, ii.Ref)
				ii.MarkAt = now
			}
		}
	}
}

func (rd *roundRun) readMarks() error {
	var ss []Search
	if rd.doSearch {
		ss = rd.searches
	}
	raw, answered := rd.readSearchFirstPages(ss)
	parts, err := rd.readMarkBatches()
	if err != nil {
		return err
	}
	if err := rd.readSearches(answered, raw); err != nil {
		return err
	}
	if rd.doSearch {
		rd.r.State.SearchAt = rd.now
	}
	if err := rd.takeMarks(parts); err != nil {
		return err
	}
	for k, m := range rd.marks {
		if e := rd.ents[k]; e != nil {
			e.MarkAt, e.State, e.NotFound = rd.now, m.State, 0
		}
	}
	return nil
}

type marksPart struct {
	raw     map[string]json.RawMessage
	aliases map[string]string
}

func (rd *roundRun) marksCall(bss []Search, refs []Ref) (marksPart, map[string]bool, error) {
	aliases := repoAliases(refs)
	data, errs, err := marksRead(rd.ctx, rd.gh, bss, refs)
	if err != nil && timedOut(err) {
		rd.logf("marks read: %d ref(s), call timed out, asked once more: %v", len(refs), err)
		data, errs, err = marksRead(rd.ctx, rd.gh, bss, refs)
	}
	if err != nil {
		return marksPart{}, nil, err
	}
	miss, _, other := aliasErrs(errs, aliases)
	if other != nil {
		return marksPart{}, nil, other
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return marksPart{}, nil, fmt.Errorf("decode: %w", err)
	}
	return marksPart{raw, aliases}, miss, nil
}

// readSearchFirstPages (#search-split): each search is its own call, never
// with marks: the live searches together took 9 s of GitHub's ~10 s limit
// (mergeability per PR), so a first call with them and 40 marks timed out and
// failed the round. A search that fails is unread this round: the round goes
// on incomplete (nothing untracked) and names it in Result.Unread.
func (rd *roundRun) readSearchFirstPages(ss []Search) (map[string]json.RawMessage, []Search) {
	raw := map[string]json.RawMessage{}
	var answered []Search
	for _, s := range ss {
		ps, _, err := rd.marksCall([]Search{s}, nil)
		if err == nil && (len(ps.raw[s.Alias]) == 0 || string(ps.raw[s.Alias]) == "null") {
			err = fmt.Errorf("no answer")
		}
		if err != nil {
			rd.logf("search %s (%s): unread: %v; nothing untracked this round", s.Alias, s.Query, err)
			rd.r.Unread = append(rd.r.Unread, fmt.Sprintf("search %s (%s): %s", s.Alias, s.Query, cut(err.Error(), 200)))
			rd.complete = false
			continue
		}
		raw[s.Alias] = ps.raw[s.Alias]
		answered = append(answered, s)
	}
	return raw, answered
}

// readMarkBatches (#174): the marks are cut into calls of at most
// MarksBatchRefs refs and MarksBatchBytes bytes (one 35 KB call timed out on
// GitHub and failed the whole round); a call that fails is split in two and
// each half asked once; a half that still fails is left unread this round (no
// mark, so nothing it holds is untracked or forgotten: the round is
// incomplete).
func (rd *roundRun) readMarkBatches() ([]marksPart, error) {
	var parts []marksPart
	miss := map[string]bool{}
	var unread []Ref
	var batches [][]Ref
	if len(rd.due) > 0 {
		batches = marksBatches(nil, rd.due)
	}
	for i, b := range batches {
		pb, mb, err := rd.marksCall(nil, b)
		if err == nil {
			parts = append(parts, pb)
			maps.Copy(miss, mb)
			continue
		}
		halves := [][]Ref{b}
		if len(b) > 1 {
			halves = [][]Ref{b[:len(b)/2], b[len(b)/2:]}
			rd.logf("marks read: call %d of %d (%d refs) failed: %v; split in two", i+1, len(batches), len(b), err)
		}
		for _, h := range halves {
			if len(halves) > 1 {
				ph, mh, herr := rd.marksCall(nil, h)
				if herr == nil {
					parts = append(parts, ph)
					maps.Copy(miss, mh)
					continue
				}
				err = herr
			}
			rd.r.Unread = append(rd.r.Unread, fmt.Sprintf("marks: %d refs: %s", len(h), cut(err.Error(), 200)))
			rd.logf("marks read: %d refs unread this round: %v; nothing untracked this round", len(h), err)
			unread = append(unread, h...)
		}
	}
	if len(unread) > 0 {
		rd.complete = false
		for _, ref := range unread {
			if ii := rd.r.State.IdleIssues[IssueKey(ref.Repo, ref.N)]; ii != nil && ref.Issue {
				ii.MarkAt = time.Time{} // asked again next round
			}
		}
	}
	for k := range miss {
		repo, n, ok := parseEitherKey(k)
		if !ok {
			continue
		}
		// #124: a listed number GitHub has no issue or PR for is dropped
		// like any other and named on the register; the round goes on.
		delete(miss, k)
		listed := IssueKey(repo, n)
		if _, ok := rd.explicit[listed]; !ok {
			listed = ChildKey(repo, n)
		}
		miss[listed] = true
		rd.unresolved[listed] = rd.explicit[listed]
	}
	rd.missing = miss
	return parts, nil
}

type searchPage struct {
	IssueCount int `json:"issueCount"`
	PageInfo   struct {
		HasNext bool   `json:"hasNextPage"`
		End     string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []MarkNode `json:"nodes"`
}

// searchPages: cursors are offsets, so a search that moves between two of its
// pages can skip a PR or answer one twice (review F1). So a search counts its
// DISTINCT PRs, and every page must give the first page's issueCount.
type searchPages struct {
	seen    map[string]map[int]bool // distinct PRs read so far, by search alias
	counted map[string]int          // the first page's issueCount, by alias
	moved   map[string]int          // a later page's differing issueCount, by alias (-1: none)
	after   map[string]string       // the next page's cursor, by alias
	pages   map[string]int          // pages read, by alias
}

func (sp *searchPages) take(s Search, pg searchPage) {
	if sp.pages[s.Alias] == 0 {
		sp.counted[s.Alias] = pg.IssueCount
		sp.moved[s.Alias] = -1
		sp.seen[s.Alias] = map[int]bool{}
	} else if pg.IssueCount != sp.counted[s.Alias] && sp.moved[s.Alias] < 0 {
		sp.moved[s.Alias] = pg.IssueCount
	}
	sp.pages[s.Alias]++
	if pg.PageInfo.HasNext {
		sp.after[s.Alias] = pg.PageInfo.End
	} else {
		delete(sp.after, s.Alias)
	}
	for _, n := range pg.Nodes {
		if n.Number != 0 {
			sp.seen[s.Alias][n.Number] = true
		}
	}
}

func (rd *roundRun) searchFound(s Search, pg searchPage) {
	ents, p := rd.ents, rd.p
	for _, n := range pg.Nodes {
		if n.Number == 0 {
			continue
		}
		k := ChildKey(s.Repo, n.Number)
		rd.inSearch[k] = true
		rd.marks[k] = n.Mark()
		if ents[k] == nil {
			ents[k] = &Entity{Repo: s.Repo, N: n.Number, Rule: s.Rule, Tier: tierOr(p.Config.Rules[s.Rule].Tier), Since: rd.now}
		}
		if r0, ok := rd.matched[k]; !ok || s.Rule < r0 {
			rd.matched[k] = s.Rule
		}
		if rd.by[k] == nil {
			rd.by[k] = map[string]bool{}
		}
		rd.by[k][s.By] = true
		if s.By == ByAuthor && p.Ours != "" && strings.EqualFold(s.Author, p.Ours) {
			rd.mine[k] = true
		}
	}
}

// readSearches (#71gg-d3b): a search past SearchFirst is read on, page by
// page (after its cursor), up to SearchPages pages; it counts as complete only
// when its last page was read and it answered every PR it counts.
func (rd *roundRun) readSearches(ss []Search, raw map[string]json.RawMessage) error {
	sp := &searchPages{seen: map[string]map[int]bool{}, counted: map[string]int{}, moved: map[string]int{}, after: map[string]string{}, pages: map[string]int{}}
	take := func(s Search, pg searchPage) {
		sp.take(s, pg)
		rd.searchFound(s, pg)
	}
	for _, s := range ss {
		var pg searchPage
		if err := json.Unmarshal(raw[s.Alias], &pg); err != nil {
			return fmt.Errorf("marks read: %s: %w", s.Alias, err)
		}
		take(s, pg)
	}
	for {
		var next []Search
		for _, s := range ss {
			if _, ok := sp.after[s.Alias]; ok && sp.pages[s.Alias] < SearchPages {
				next = append(next, s)
			}
		}
		if len(next) == 0 {
			break
		}
		pdata, _, perr := rd.gh.GraphQLPartial(rd.ctx, SearchPageQuery(next, sp.after))
		var praw map[string]json.RawMessage
		if perr == nil {
			perr = json.Unmarshal(pdata, &praw)
		}
		if perr != nil {
			// The pages read so far stand; the search stays incomplete
			// (nothing it no longer answers is untracked this round).
			for _, s := range next {
				rd.logf("search %s (%s): page %d unread: %v; nothing untracked this round", s.Alias, s.Query, sp.pages[s.Alias]+1, perr)
				rd.r.Unread = append(rd.r.Unread, fmt.Sprintf("search %s (%s) page %d: %s", s.Alias, s.Query, sp.pages[s.Alias]+1, cut(perr.Error(), 200)))
			}
			rd.complete = false
			break
		}
		for _, s := range next {
			var pg searchPage
			pr := praw[s.Alias]
			err := json.Unmarshal(pr, &pg)
			if err == nil && (len(pr) == 0 || string(pr) == "null") {
				err = fmt.Errorf("no answer") // an alias error answers null
			}
			if err != nil {
				rd.logf("search %s (%s): page %d unread: %v; nothing untracked this round", s.Alias, s.Query, sp.pages[s.Alias]+1, err)
				rd.r.Unread = append(rd.r.Unread, fmt.Sprintf("search %s (%s) page %d: %s", s.Alias, s.Query, sp.pages[s.Alias]+1, cut(err.Error(), 200)))
				rd.complete = false
				delete(sp.after, s.Alias)
				continue
			}
			take(s, pg)
		}
	}
	for _, s := range ss {
		if m := sp.moved[s.Alias]; m >= 0 {
			rd.complete = false
			rd.logf("search %s (%s): moved between pages (%d PRs, then %d); nothing untracked this round", s.Alias, s.Query, sp.counted[s.Alias], m)
		} else if _, more := sp.after[s.Alias]; more || len(sp.seen[s.Alias]) < sp.counted[s.Alias] {
			rd.complete = false
			rd.logf("search %s (%s): %d PRs, %d read in %d page(s); nothing untracked this round", s.Alias, s.Query, sp.counted[s.Alias], len(sp.seen[s.Alias]), sp.pages[s.Alias])
		}
	}
	return nil
}

func (rd *roundRun) takeMarks(parts []marksPart) error {
	marks := rd.marks
	for _, part := range parts {
		for alias, repo := range part.aliases {
			var nodes map[string]json.RawMessage
			if err := json.Unmarshal(part.raw[alias], &nodes); err != nil {
				return fmt.Errorf("marks read: %s: %w", alias, err)
			}
			for name, node := range nodes {
				if len(node) == 0 || string(node) == "null" {
					continue
				}
				if strings.HasPrefix(name, "e") {
					k, n, err := listedMark(repo, alias, name, node, marks)
					if err != nil {
						return err
					}
					resolveListed(rd.ents, rd.explicit, repo, n, k, rd.logf)
					continue
				}
				if strings.HasPrefix(name, "i") {
					var n IssueMarkNode
					if err := json.Unmarshal(node, &n); err != nil {
						return fmt.Errorf("marks read: %s.%s: %w", alias, name, err)
					}
					marks[IssueKey(repo, n.Number)] = n.Mark()
					continue
				}
				var n MarkNode
				if err := json.Unmarshal(node, &n); err != nil {
					return fmt.Errorf("marks read: %s.%s: %w", alias, name, err)
				}
				marks[ChildKey(repo, n.Number)] = n.Mark()
			}
		}
	}
	return nil
}

// listedMark (#124): an explicit number, resolved as what it is.
func listedMark(repo, alias, name string, node json.RawMessage, marks map[string]Mark) (string, int, error) {
	var t struct {
		Typename string `json:"__typename"`
		Number   int    `json:"number"`
	}
	if err := json.Unmarshal(node, &t); err != nil || t.Number == 0 {
		return "", 0, fmt.Errorf("marks read: %s.%s: %v", alias, name, err)
	}
	var k string
	if t.Typename == "PullRequest" {
		var n MarkNode
		if err := json.Unmarshal(node, &n); err != nil {
			return "", 0, fmt.Errorf("marks read: %s.%s: %w", alias, name, err)
		}
		k = ChildKey(repo, n.Number)
		marks[k] = n.Mark()
	} else {
		var n IssueMarkNode
		var is struct {
			IState string `json:"istate"`
		}
		if err := json.Unmarshal(node, &n); err != nil || json.Unmarshal(node, &is) != nil {
			return "", 0, fmt.Errorf("marks read: %s.%s: %v", alias, name, err)
		}
		n.State = is.IState // eitherIssueSel's alias
		k = IssueKey(repo, n.Number)
		marks[k] = n.Mark()
	}
	return k, t.Number, nil
}
