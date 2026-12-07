package ghcache

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// issue-trees: one roots form per repo lists the repo's issue 0 forms, newest first, for the order page.

func rowsOf(t *testing.T, raw json.RawMessage) []RootRow {
	t.Helper()
	var rows []RootRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("rows %s: %v", raw, err)
	}
	return rows
}

func formsOf(rows []RootRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Form
	}
	return out
}

func rootsWrite(r Result, key string) (json.RawMessage, bool) {
	for _, f := range r.Forms {
		if f.Key == key && !f.Retire {
			raw, ok := f.Set[model.GHCacheRootsRowsKey]
			return raw, ok
		}
	}
	return nil, false
}

func TestTheRootsFormListsTheHeldIssueZerosButNotOneLeavingThisRound(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	r := w.run(t, now, false)
	key := RootsKey(capRepo)
	raw, ok := rootsWrite(r, key)
	if !ok {
		t.Fatalf("no roots form written: forms %+v", r.Forms)
	}
	got := fmt.Sprint(formsOf(rowsOf(t, raw)))
	want := fmt.Sprint([]string{w.kids[IssueKey(capRepo, 500)], w.kids[IssueKey(capRepo, 502)], w.kids[IssueKey(capRepo, 503)]})
	if got != want {
		t.Fatalf("rows %s, want %s (#501 is archived this round)", got, want)
	}
	if _, held := w.kids[key]; !held || key != "widget-roots" {
		t.Fatalf("the roots form %s is not held: %v", key, w.kids)
	}
	kept := func(r Result) {
		t.Helper()
		for _, k := range retires(r) {
			if k == key {
				t.Fatalf("the roots form was retired while its repo holds issue 0 forms")
			}
		}
	}
	kept(w.run(t, now.Add(time.Minute), false)) // the forms' gh landed in round 1: its updated_at reaches the rows
	r = w.run(t, now.Add(2*time.Minute), false)
	kept(r)
	if raw, ok := rootsWrite(r, key); ok {
		t.Fatalf("unchanged rows written again: %s", raw)
	}
	w.owned[key][model.GHCacheRootsRowsKey] = json.RawMessage(`[]`)
	r = w.run(t, now.Add(3*time.Minute), false)
	if raw, ok := rootsWrite(r, key); !ok || fmt.Sprint(formsOf(rowsOf(t, raw))) != want {
		t.Fatalf("a seat's edit of the rows is not put back: %s", raw)
	}
}

func rootsPass(children map[string]string, owned map[string]map[string]json.RawMessage) Pass {
	return Pass{Config: &Config{Repos: []string{"example/repo", "example/other"}}, Children: children, Owned: owned}
}

func praxisOwned(px, updated string) map[string]json.RawMessage {
	m := map[string]json.RawMessage{"praxis": json.RawMessage(px)}
	if updated != "" {
		m["gh"] = json.RawMessage(fmt.Sprintf(`{"updated_at":%q}`, updated))
	}
	return m
}

func TestTheRowsAreTheIssueZerosNewestFirst(t *testing.T) {
	kids := map[string]string{
		"repo-issue-1": "@00000001", "repo-issue-2": "@00000002", "repo-issue-3": "@00000003", "repo-issue-4": "@00000004",
		"repo-pr-5": "@00000005", "other-pr-1": "@00000006",
	}
	owned := map[string]map[string]json.RawMessage{
		"repo-issue-1": praxisOwned(`{"topic":"Old","k":0,"n":1,"status":"split"}`, "2026-12-01T00:00:00Z"),
		"repo-issue-2": praxisOwned(`{"topic":"Old","k":1,"n":1,"parent":1,"status":"claimed"}`, "2026-12-05T00:00:00Z"),
		"repo-issue-3": praxisOwned(`{"topic":"Deep","k":0,"n":2,"parent":2,"status":"claimed"}`, "2026-12-03T00:00:00Z"),
		"repo-issue-4": {"gh": json.RawMessage(`{"updated_at":"2026-12-06T00:00:00Z"}`)},
		"repo-pr-5":    {}, "other-pr-1": {},
	}
	p := rootsPass(kids, owned)
	roots := rootsKeys(p)
	if fmt.Sprint(roots) != "map[repo-roots:example/repo]" {
		t.Fatalf("roots %v: want one for the repo with issue 0s, none for a repo of PRs", roots)
	}
	fws := rootsWrites(p, roots, nil)
	if len(fws) != 1 || fws[0].Key != "repo-roots" {
		t.Fatalf("writes %+v", fws)
	}
	want := `[{"form":"@00000003","topic":"Deep","status":"claimed","updated_at":"2026-12-03T00:00:00Z"},` +
		`{"form":"@00000001","topic":"Old","status":"split","updated_at":"2026-12-01T00:00:00Z"}]`
	if got := string(fws[0].Set[model.GHCacheRootsRowsKey]); got != want {
		t.Fatalf("rows\n got %s\nwant %s", got, want)
	}
}

func TestAnUnreadIssueFormHoldsTheRowsBack(t *testing.T) {
	kids := map[string]string{"repo-issue-1": "@00000001", "repo-issue-2": "@00000002", "repo-roots": "@000000aa"}
	owned := map[string]map[string]json.RawMessage{
		"repo-issue-1": praxisOwned(`{"topic":"T","k":0,"n":1,"status":"claimed"}`, ""),
		"repo-roots":   {model.GHCacheRootsRowsKey: json.RawMessage(`[]`)},
	}
	p := rootsPass(kids, owned)
	if fws := rootsWrites(p, rootsKeys(p), nil); len(fws) != 0 {
		t.Fatalf("rows written from a partial read: %+v", fws)
	}
}

func TestTheRootsFormStaysWhileTheRepoHoldsIssueFormsAndRetiresAfter(t *testing.T) {
	kids := map[string]string{"repo-issue-1": "@00000001", "repo-roots": "@000000aa"}
	owned := map[string]map[string]json.RawMessage{"repo-issue-1": {}, "repo-roots": {}}
	if roots := rootsKeys(rootsPass(kids, owned)); roots["repo-roots"] == "" {
		t.Fatalf("a held roots form left while its repo holds an issue form (unread praxis): %v", roots)
	}
	delete(kids, "repo-issue-1")
	if roots := rootsKeys(rootsPass(kids, owned)); len(roots) != 0 {
		t.Fatalf("a roots form kept with no issue form in its repo: %v", roots)
	}
	p := rootsPass(map[string]string{"repo-issue-1": "@00000001", "repo-roots": "@000000aa"}, owned)
	p.Config.Repos = []string{"example/other"}
	if roots := rootsKeys(p); len(roots) != 0 {
		t.Fatalf("a roots form kept for a repo no longer configured: %v", roots)
	}
}

func TestARepoWithIssueFormsButNoIssueZeroGetsNoRootsForm(t *testing.T) {
	kids := map[string]string{"repo-issue-1": "@00000001", "repo-issue-2": "@00000002"}
	owned := map[string]map[string]json.RawMessage{
		"repo-issue-1": {},
		"repo-issue-2": praxisOwned(`{"topic":"T","k":1,"n":1,"parent":9,"status":"claimed"}`, ""),
	}
	if roots := rootsKeys(rootsPass(kids, owned)); len(roots) != 0 {
		t.Fatalf("roots %v for a repo without an issue 0 form", roots)
	}
}

func TestTheRootsFormsComeOutOfMaxChildrenNotConfigMax(t *testing.T) {
	kids := map[string]string{"repo-issue-1": "@00000001", "repo-roots": "@000000aa", "repo-pr-2": "@00000002"}
	owned := map[string]map[string]json.RawMessage{"repo-issue-1": praxisOwned(`{"topic":"T","k":0,"n":1,"status":"claimed"}`, "")}
	p := rootsPass(kids, owned)
	if n := heldEntities(p); n != 2 {
		t.Fatalf("held entities %d, want 2 (the roots form is not one)", n)
	}
	p.Config.Max = 90
	if n := entityMax(p); n != 90 {
		t.Fatalf("entity max %d at config.max 90, want 90", n)
	}
	p.Config.Max = MaxMax
	if n := entityMax(p); n != MaxMax-1 {
		t.Fatalf("entity max %d at config.max %d, want %d: the roots form must fit under MaxChildren", n, MaxMax, MaxMax-1)
	}
}
