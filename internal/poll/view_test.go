package poll

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// A view's round input is the gh of each of its PRs' cache entity forms and
// of each woken PR (it joins the critic this round), each read once; never
// an unlisted child, nothing for a PR the cache does not hold; a cache that
// is not a GitHub cache fails the round. RED if a woken PR is left out, a PR
// is read twice, an unlisted child is read, or a wrong cache is accepted.
func TestAViewReadsItsPRsAndWokenPRsCacheForms(t *testing.T) {
	w := &model.Critic{Name: "lf", Mode: model.ModeReview, Cache: "gh-cache", View: true,
		PRs: []model.PRRef{{Owner: "acme", Repo: "widget", Number: 1}, {Owner: "acme", Repo: "widget", Number: 2}}}
	cache := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	cache.Runtime.Children = map[string]string{"widget-pr-1": "@c1", "widget-pr-2": "@c2", "widget-pr-9": "@c9", "widget-pr-5": "@c5"}
	forms := map[string]map[string]json.RawMessage{
		"@c1": {"gh": json.RawMessage(`{"number":1}`), "sync": json.RawMessage(`{}`)},
		"@c9": {"gh": json.RawMessage(`{"number":9}`)},
		"@c5": {"gh": json.RawMessage(`{"number":5}`)},
	}
	var loaded, reads []string
	load := func(name string) (*model.Critic, error) { loaded = append(loaded, name); return cache, nil }
	read := func(id string) (map[string]json.RawMessage, error) {
		reads = append(reads, id)
		if id == "@c2" {
			return nil, errors.New("form @c2: not found") // retired between the listing and the read
		}
		return forms[id], nil
	}
	owned, err := viewOwned(w, []string{"acme/widget#2", "acme/widget#9", "not a pr"}, load, read)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]json.RawMessage{
		"widget-pr-1": {"gh": json.RawMessage(`{"number":1}`)},
		"widget-pr-9": {"gh": json.RawMessage(`{"number":9}`)},
	}
	if !reflect.DeepEqual(owned, want) {
		t.Fatalf("owned %v, want %v", owned, want)
	}
	if got := strings.Join(reads, " "); got != "@c1 @c2 @c9" {
		t.Fatalf("read %q; want @c1 @c2 @c9 (listed, then woken; each once; never the unlisted @c5)", got)
	}
	if got := strings.Join(loaded, " "); got != "gh-cache" {
		t.Fatalf("loaded %q; want the critic's cache gh-cache", got)
	}

	other := &model.Critic{Name: "gh-cache", Mode: model.ModeReview}
	_, err = viewOwned(w, nil, func(string) (*model.Critic, error) { return other, nil }, read)
	if err == nil || err.Error() != "cache gh-cache is github-pr, not github-cache" {
		t.Fatalf("a cache that is not a GitHub cache: %v", err)
	}
	_, err = viewOwned(w, nil, func(string) (*model.Critic, error) { return nil, errors.New("no critic named gh-cache") }, read)
	if err == nil || err.Error() != "cache gh-cache: no critic named gh-cache" {
		t.Fatalf("a cache that is gone: %v", err)
	}
}
