package author

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jack-work/ebac/internal/livetest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/forge/forgetest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func apr(n int, state string, draft bool, head string) forge.AuthoredPR {
	return forge.AuthoredPR{Repo: "example-org/example-repo", Number: n, URL: "https://x/pull/" + head, Title: "t", State: state, Draft: draft, Head: head}
}

func authorKinds(ev []model.Event) map[string]model.Tier {
	m := map[string]model.Tier{}
	for _, e := range ev {
		m[string(e.PR)+" "+string(e.Kind)] = e.Tier
	}
	return m
}

func TestAuthorDiff(t *testing.T) {
	st := &model.AuthorState{}
	if ev := authorDiff(st, []forge.AuthoredPR{apr(1, "OPEN", false, "a"), apr(2, "OPEN", true, "b"), apr(3, "MERGED", false, "c")}, time.Time{}, nil); len(ev) != 0 {
		t.Fatalf("first round must only record: %+v", ev)
	}
	ev := authorDiff(st, []forge.AuthoredPR{
		apr(1, "MERGED", false, "a"), // merged -> wake
		apr(2, "OPEN", false, "b"),   // draft turned ready -> wake new
		apr(3, "MERGED", false, "c"), // unchanged
		apr(4, "OPEN", false, "d"),   // new -> wake
		apr(5, "OPEN", true, "e"),    // new draft -> record
		apr(6, "MERGED", false, "f"), // opened and merged between rounds -> wake merged
	}, time.Time{}, nil)
	got := authorKinds(ev)
	want := map[string]model.Tier{
		"example-org/example-repo#1 author_pr_merged": model.TierWake,
		"example-org/example-repo#2 author_pr_new":    model.TierWake,
		"example-org/example-repo#4 author_pr_new":    model.TierWake,
		"example-org/example-repo#5 author_pr_draft":  model.TierRecord,
		"example-org/example-repo#6 author_pr_merged": model.TierWake,
	}
	if len(got) != len(want) {
		t.Fatalf("events %v; want %v", got, want)
	}
	for k, tier := range want {
		if got[k] != tier {
			t.Fatalf("%s: tier %v; all %v", k, got[k], got)
		}
	}
	ev = authorDiff(st, []forge.AuthoredPR{
		apr(1, "MERGED", false, "a"), apr(2, "OPEN", false, "b2"), apr(3, "MERGED", false, "c"),
		apr(4, "CLOSED", false, "d"), apr(5, "OPEN", true, "e"), apr(6, "MERGED", false, "f"),
	}, time.Time{}, nil)
	got = authorKinds(ev)
	if got["example-org/example-repo#2 author_pr_head_moved"] != model.TierRecord || got["example-org/example-repo#4 author_pr_closed"] != model.TierRecord || len(got) != 2 {
		t.Fatalf("head move + close must be recorded only: %v", got)
	}
	if (&model.Delta{Events: ev}).WakeWorthy() {
		t.Fatal("a round of closes and head moves woke the seat")
	}
	ev = authorDiff(st, []forge.AuthoredPR{apr(4, "OPEN", false, "d")}, time.Time{}, nil)
	if authorKinds(ev)["example-org/example-repo#4 author_pr_reopened"] != model.TierRecord {
		t.Fatalf("reopen: %v", authorKinds(ev))
	}
}

func TestListAuthoredPRsArgsAndParse(t *testing.T) {
	t.Setenv("EBAC_FAKE_LOG", t.TempDir()+"/calls")
	g := forgetest.FakeGH(t, "author")
	since := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	closedSince := time.Date(2026, 11, 12, 6, 0, 0, 0, time.UTC)
	prs, err := g.ListAuthoredPRs(context.Background(), "example-org/example-repo", "user-q", since, closedSince)
	if err != nil {
		t.Fatal(err)
	}
	// The fake answers both calls with the same two PRs: deduplicated, once each.
	if len(prs) != 2 || prs[0].Head != "ffff8f68aaaa" || prs[1].State != "MERGED" || prs[1].Merged == "" || prs[0].Merged != "" {
		t.Fatalf("parsed %+v", prs)
	}
	b, _ := os.ReadFile(os.Getenv("EBAC_FAKE_LOG"))
	if n := strings.Count(string(b), "CALL "); n != 1 {
		t.Fatalf("want ONE gh call (both searches aliased in one GraphQL query: one point), got %d:\n%s", n, b)
	}
	for _, want := range []string{"api graphql", "rateLimit{cost remaining resetAt}",
		`s0: search(type:ISSUE, first:100, query:"repo:example-org/example-repo is:pr author:user-q is:open updated:>=2026-10-15T00:00:00Z sort:updated-desc")`,
		`s1: search(type:ISSUE, first:100, query:"repo:example-org/example-repo is:pr author:user-q is:closed closed:>=2026-11-12T06:00:00Z updated:>=2026-10-15T00:00:00Z sort:updated-desc")`,
	} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("the call lacks %q: %s", want, b)
		}
	}
}

func TestAuthorBrief(t *testing.T) {
	w := &model.Critic{Name: "author-x", FormID: "@f", Author: &model.AuthorRef{Login: "user-q"}}
	w.Runtime.Round = 7
	b := authorBrief(w, []model.Event{
		{Kind: EvAuthorNew, Tier: model.TierWake, PR: "example-org/example-repo#4", URL: "u4", Detail: "new one"},
		{Kind: EvAuthorMerged, Tier: model.TierWake, PR: "example-org/example-repo#1", URL: "u1", Detail: "merged one"},
		{Kind: EvAuthorHead, Tier: model.TierRecord, PR: "example-org/example-repo#2"},
	})
	for _, want := range []string{"- NEW example-org/example-repo#4 u4 new one", "- MERGED example-org/example-repo#1 u1 merged one", "(1 background change(s)", "ebac ack --critic author-x --round 7"} {
		if !strings.Contains(b, want) {
			t.Fatalf("brief lacks %q:\n%s", want, b)
		}
	}
}

func TestLiveAuthorWatchRoundsAndWindowEnd(t *testing.T) {
	f := liveOrSkip(t)
	ctx := context.Background()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	st.Root = t.TempDir()
	id, err := f.FormNew(ctx, "ebac-livetest-author")
	if err != nil {
		t.Fatal(err)
	}
	livetest.Remove(t, f, id)
	w := &model.Critic{Name: "livetest-author-" + strings.TrimPrefix(id, "@")[:8], Mode: model.ModeAuthor, Source: "github-author",
		Host: "microsoft.ghe.com", CreatedAt: time.Now().UTC(), FormID: id,
		Author: &model.AuthorRef{Login: "user-q", Since: time.Now().Add(-time.Hour), Repos: []string{"example-org/example-repo"}}}
	if err := st.SaveCriticRecordingForTest(ctx, w); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	gh := forgetest.FakeGH(t, "author")
	gh.Host = "github.com" // the poller's default: the round must retarget it to the critic's host
	p := &poll.Poller{Store: st, Fig: f, Out: &out, Plugins: plugin.InProc{"gh": Plugin{GH: gh}.Handle}}
	if err := p.Poll(ctx, w.Name); err != nil {
		t.Fatalf("round: %v", err)
	}
	if gh.Host != "microsoft.ghe.com" {
		t.Fatalf("round ran against %s, not the critic's host", gh.Host)
	}
	form, err := f.Form(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(form["authored"])
	if !strings.Contains(string(raw), `"example-org/example-repo#61586"`) || !strings.Contains(string(raw), `"MERGED"`) {
		t.Fatalf("authored key: %s", raw)
	}
	c, _ := st.LoadCritic(ctx, w.Name)
	if len(c.Runtime.Author.Seen) != 2 || len(c.Runtime.PendingEvents) != 0 {
		t.Fatalf("baseline: seen %d pending %d", len(c.Runtime.Author.Seen), len(c.Runtime.PendingEvents))
	}
	past := time.Now().Add(-time.Minute)
	c.Author.Until = &past
	if err := st.SaveCriticRecordingForTest(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := p.Poll(ctx, w.Name); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.LoadCritic(ctx, w.Name); !c.Runtime.Stopped || !strings.Contains(c.Runtime.StopReason, "window ended") {
		t.Fatalf("not stopped at the window end: %+v", c.Runtime)
	}
}

// An unseen PR that re-entered the window (updated again, created before the previous good round) is adopted
// silently; one created after it is NEW. Control: with no previous round known, unseen is news (as before).
func TestAuthorDiffReentryIsNotNews(t *testing.T) {
	prev := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	old := apr(10, "OPEN", false, "x")
	old.Created = "2026-09-01T00:00:00Z"
	fresh := apr(11, "OPEN", false, "y")
	fresh.Created = "2026-11-09T12:30:00Z"
	oldMerge := apr(12, "MERGED", false, "z")
	oldMerge.Created, oldMerge.Merged = "2026-09-01T00:00:00Z", "2026-09-02T00:00:00Z"
	st := &model.AuthorState{Seen: map[string]model.AuthorSeen{"example-org/example-repo#1": {State: "OPEN"}}}
	got := authorKinds(authorDiff(st, []forge.AuthoredPR{old, fresh, oldMerge}, prev, nil))
	if len(got) != 1 || got["example-org/example-repo#11 author_pr_new"] != model.TierWake {
		t.Fatalf("re-entry: %v; want only #11 new", got)
	}
	if _, ok := st.Seen["example-org/example-repo#10"]; !ok {
		t.Fatal("a re-entered PR must still be adopted into seen")
	}
	st = &model.AuthorState{Seen: map[string]model.AuthorSeen{"example-org/example-repo#1": {State: "OPEN"}}}
	if got := authorKinds(authorDiff(st, []forge.AuthoredPR{old}, time.Time{}, nil)); got["example-org/example-repo#10 author_pr_new"] != model.TierWake {
		t.Fatalf("control: with no cutoff an unseen PR is news: %v", got)
	}
}

func authorRound(t *testing.T, w *model.Critic, scenario string) *plugin.Reply {
	t.Helper()
	rep, err := plugin.InProc{"gh": Plugin{GH: forgetest.FakeGH(t, scenario)}.Handle}.Call(context.Background(), "gh",
		plugin.Request{Op: plugin.OpRound, Critic: *w})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func authoredLen(t *testing.T, raw json.RawMessage) int {
	t.Helper()
	var m map[string]forge.AuthoredPR
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("authored %s: %v", raw, err)
	}
	return len(m)
}

// author-userq: 200 PRs (133 open, 67 merged long ago) is a set of 50 and no failure: the 50 most recently updated
// OPEN PRs (over the cap, closed/merged go first), no long-merged PR; the fetch is two calls by state; an unchanged
// set writes no key. A form written before (200 seen) is pruned on its first round.
func TestAuthorSetByStateCapped(t *testing.T) {
	log := t.TempDir() + "/calls"
	t.Setenv("EBAC_FAKE_LOG", log)
	w := &model.Critic{Name: "author-x", FormID: "@x", Source: "github-author", Host: "microsoft.ghe.com",
		Author: &model.AuthorRef{Login: "user-q", Since: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Repos: []string{"example-org/example-repo"}}}
	w.Runtime.Author = &model.AuthorState{Seen: map[string]model.AuthorSeen{}}
	for i := 0; i < 200; i++ {
		state := "OPEN"
		if i%3 == 0 {
			state = "MERGED"
		}
		w.Runtime.Author.Seen[fmt.Sprintf("example-org/example-repo#%d", 70000+i)] = model.AuthorSeen{State: state, Head: fmt.Sprintf("%040d", i)[:12]}
	}
	w.Runtime.LastSuccess = time.Date(2026, 11, 9, 13, 0, 0, 0, time.UTC)

	rep := authorRound(t, w, "author200")
	if rep.Error != "" {
		t.Fatalf("a 200-PR author failed the round: %s", rep.Error)
	}
	var view map[string]map[string]any
	if err := json.Unmarshal(rep.Set["authored"], &view); err != nil {
		t.Fatal(err)
	}
	if len(view) != model.DefaultAuthorRecent {
		t.Fatalf("authored holds %d PRs; want the cap %d", len(view), model.DefaultAuthorRecent)
	}
	for k, v := range view {
		if v["state"] != "OPEN" {
			t.Fatalf("%s (%v) kept over the cap while open PRs were evicted", k, v["state"])
		}
	}
	// 70001 is the newest open PR, 70000 is merged long ago (outside ClosedKeep): in, out.
	if view["example-org/example-repo#70001"] == nil || view["example-org/example-repo#70000"] != nil {
		t.Fatal("not the newest open PRs, or a long-merged PR kept")
	}
	if n := len(rep.Critic.Runtime.Author.Seen); n != model.DefaultAuthorRecent {
		t.Fatalf("seen-state not pruned to the set: %d", n)
	}
	if len(rep.Events) != 0 {
		t.Fatalf("long-known PRs announced as news: %d events", len(rep.Events))
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "is:open updated:>=") || !strings.Contains(string(calls), "is:closed closed:>=") {
		t.Fatalf("the fetch is not by state: %s", calls)
	}
	again := authorRound(t, rep.Critic, "author200")
	if _, ok := again.Set["authored"]; ok || again.Error != "" {
		t.Fatalf("an unchanged set wrote authored again (error %q)", again.Error)
	}
	w2 := *rep.Critic
	w2.Author = &model.AuthorRef{Login: "user-q", Since: w.Author.Since, Repos: []string{"example-org/example-repo"}, Recent: 7}
	if n := authoredLen(t, authorRound(t, &w2, "author200").Set["authored"]); n != 7 {
		t.Fatalf("--recent 7 gave %d", n)
	}
}

// The flap: a quiet open PR stays on the key while 60 newer PRs move (the recency window dropped it and re-added it
// on its next update: author-userq 299 removals for 15 live entries a day). Positive control: the same PR merged
// past ClosedKeep does leave, so the check can see a removal.
func TestByStateKeepsQuietOpenPR(t *testing.T) {
	now := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	quiet := forge.AuthoredPR{Repo: "example-org/example-repo", Number: 1, State: "OPEN", Updated: "2026-11-02T00:00:00Z"}
	var prs []forge.AuthoredPR
	for i := 0; i < 60; i++ {
		prs = append(prs, forge.AuthoredPR{Repo: "example-org/example-repo", Number: 100 + i, State: "MERGED",
			Updated: now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339), Merged: now.Add(-48 * time.Hour).Format(time.RFC3339)})
	}
	got := byState(append(prs, quiet), now, 50)
	if len(got) != 1 || got[0].Number != 1 {
		t.Fatalf("want only the quiet open PR (60 newer PRs merged 2 d ago leave), got %d: %+v", len(got), got)
	}
	// Control: merged 2 d ago, it leaves; merged 1 h ago, it stays.
	quiet.State, quiet.Merged = "MERGED", now.Add(-48*time.Hour).Format(time.RFC3339)
	if got := byState([]forge.AuthoredPR{quiet}, now, 50); len(got) != 0 {
		t.Fatalf("control: a PR merged 2 d ago stayed: %+v", got)
	}
	quiet.Merged = now.Add(-time.Hour).Format(time.RFC3339)
	if got := byState([]forge.AuthoredPR{quiet}, now, 50); len(got) != 1 {
		t.Fatalf("a PR merged 1 h ago left: %+v", got)
	}
	// Over the cap: closed/merged leave before any open PR.
	var mix []forge.AuthoredPR
	for i := 0; i < 5; i++ {
		mix = append(mix, forge.AuthoredPR{Repo: "r", Number: i, State: "OPEN", Updated: "2026-11-01T00:00:00Z"})
		mix = append(mix, forge.AuthoredPR{Repo: "r", Number: 10 + i, State: "CLOSED", Closed: now.Add(-time.Hour).Format(time.RFC3339)})
	}
	got = byState(mix, now, 7)
	open := 0
	for _, pr := range got {
		if pr.State == "OPEN" {
			open++
		}
	}
	if len(got) != 7 || open != 5 {
		t.Fatalf("cap 7 over 5 open + 5 closed kept %d (open %d); want all 5 open + 2 closed", len(got), open)
	}
}

// Live, through the core: a form written before the window (authored holds 200 entries, seen 200) is pruned to the
// newest 50 by its first round; the next round leaves the key as it is.
func TestLiveAuthoredFormPrunedOnFirstRound(t *testing.T) {
	f := liveOrSkip(t)
	ctx := context.Background()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	st.Root = t.TempDir()
	id, err := f.FormNew(ctx, "ebac-livetest-author-prune")
	if err != nil {
		t.Fatal(err)
	}
	livetest.Remove(t, f, id)
	w := &model.Critic{Name: "livetest-authprune-" + strings.TrimPrefix(id, "@")[:8], Mode: model.ModeAuthor, Source: "github-author",
		Host: "microsoft.ghe.com", CreatedAt: time.Now().UTC(), FormID: id,
		Author: &model.AuthorRef{Login: "user-q", Since: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Repos: []string{"example-org/example-repo"}}}
	w.Runtime.Author = &model.AuthorState{Seen: map[string]model.AuthorSeen{}}
	old := map[string]forge.AuthoredPR{}
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("example-org/example-repo#%d", 70000+i)
		state := "OPEN"
		if i%3 == 0 {
			state = "MERGED" // as the fixture has it: no transitions, so no news on the first round
		}
		w.Runtime.Author.Seen[k] = model.AuthorSeen{State: state, Head: fmt.Sprintf("%040d", i)[:12]}
		old[k] = forge.AuthoredPR{Repo: "example-org/example-repo", Number: 70000 + i, Title: strings.Repeat("t", 80), State: "OPEN"}
	}
	w.Runtime.LastSuccess = time.Now().UTC()
	if err := st.SaveCriticRecordingForTest(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(ctx, id, func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string) {
		return map[string]json.RawMessage{"authored": model.MustJSON(old)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	authored := func() json.RawMessage {
		t.Helper()
		cf, err := st.ReadForm(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return cf.Keys["authored"]
	}
	if n := authoredLen(t, authored()); n != 200 {
		t.Fatalf("setup: authored holds %d", n)
	}
	var out strings.Builder
	p := &poll.Poller{Store: st, Fig: f, Out: &out, Plugins: plugin.InProc{"gh": Plugin{GH: forgetest.FakeGH(t, "author200")}.Handle}}
	if err := p.Poll(ctx, w.Name); err != nil {
		t.Fatalf("round: %v\n%s", err, out.String())
	}
	first := authored()
	if n := authoredLen(t, first); n != model.DefaultAuthorRecent {
		t.Fatalf("after the first round authored holds %d; want %d", n, model.DefaultAuthorRecent)
	}
	c, _ := st.LoadCritic(ctx, w.Name)
	if len(c.Runtime.Author.Seen) != model.DefaultAuthorRecent || c.Runtime.LastError != "" {
		t.Fatalf("seen %d, error %q", len(c.Runtime.Author.Seen), c.Runtime.LastError)
	}
	if err := p.Poll(ctx, w.Name); err != nil {
		t.Fatal(err)
	}
	if string(authored()) != string(first) {
		t.Fatal("an unchanged window rewrote authored")
	}
}
