package main

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/gluck/ebac/sdk/model"
)

type cwLog struct {
	mu    sync.Mutex
	woke  []string
	reads int
}

func (l *cwLog) wake(c, k string) { l.mu.Lock(); l.woke = append(l.woke, c+" "+k); l.mu.Unlock() }
func (l *cwLog) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := slices.Clone(l.woke)
	slices.Sort(out)
	return out
}

func cwRig(gh map[string]string) (*cacheWaker, *cwLog) {
	l := &cwLog{}
	cw := &cacheWaker{Wake: l.wake, ReadGH: func(_ context.Context, id string) (json.RawMessage, error) {
		l.mu.Lock()
		l.reads++
		l.mu.Unlock()
		return json.RawMessage(gh[id]), nil
	}}
	return cw, l
}

// #107: a moved entity wakes every critic the cache drives that takes its
// PR (by discover_repo + discover_author, or listed), with that PR's key;
// never a critic of another cache, another author, or a plain poller; the
// entity form is read once. RED if any of these is wrong.
func TestAMovedEntityWakesTheCriticsItsCacheDrivesThatTakeThePR(t *testing.T) {
	cache := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	cache.Runtime.Children = map[string]string{"widget-pr-4321": "@e1", "widget-pr-200": "@e2"}
	ledger := &model.Critic{Name: "ledger-front", Mode: model.ModeReview, Cache: "gh-cache", DiscoverRepo: "acme/widget", DiscoverAuthor: "Alice"}
	fast := &model.Critic{Name: "fast-review", Mode: model.ModeReview, Cache: "gh-cache",
		PRs: []model.PRRef{{Owner: "acme", Repo: "widget", Number: 200}}}
	other := &model.Critic{Name: "other-cache", Mode: model.ModeReview, Cache: "elsewhere", DiscoverRepo: "acme/widget", DiscoverAuthor: "alice"}
	poller := &model.Critic{Name: "poller", Mode: model.ModeReview, DiscoverRepo: "acme/widget", DiscoverAuthor: "alice"}
	cw, l := cwRig(map[string]string{
		"@e1": `{"kind":"pr","number":4321,"url":"https://ghe.example.com/acme/widget/pull/4321","author":"alice"}`,
		"@e2": `{"kind":"pr","number":200,"url":"https://ghe.example.com/acme/widget/pull/200","author":"someone-else"}`,
	})
	cw.Sync([]*model.Critic{cache, ledger, fast, other, poller})
	cw.Moved("gh-cache", "widget-pr-4321")
	cw.Moved("gh-cache", "widget-pr-200")
	cw.Wait()
	cw.Moved("gh-cache", "widget-pr-4321") // read once: known now
	cw.Wait()
	want := []string{"fast-review acme/widget#200", "ledger-front acme/widget#4321", "ledger-front acme/widget#4321"}
	if got := l.got(); !slices.Equal(got, want) {
		t.Fatalf("woke %q, want %q", got, want)
	}
	if l.reads != 2 {
		t.Fatalf("read the entity forms %d times, want 2 (once each)", l.reads)
	}
}

// #107: an issue entity, an unknown child or a cache with nobody driven by
// it wakes nothing. RED if it wakes.
func TestAnIssueOrUnknownEntityWakesNothing(t *testing.T) {
	cache := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	cache.Runtime.Children = map[string]string{"widget-issue-7": "@i7"}
	ledger := &model.Critic{Name: "ledger-front", Mode: model.ModeReview, Cache: "gh-cache", DiscoverRepo: "acme/widget", DiscoverAuthor: "alice"}
	cw, l := cwRig(map[string]string{"@i7": `{"kind":"issue","number":7,"url":"https://ghe.example.com/acme/widget/issues/7","author":"alice"}`})
	cw.Sync([]*model.Critic{cache, ledger})
	cw.Moved("gh-cache", "widget-issue-7")
	cw.Moved("gh-cache", "no-such-child")
	cw.Moved("nobody-driven", "widget-issue-7")
	cw.Wait()
	if got := l.got(); len(got) != 0 {
		t.Fatalf("woke %q", got)
	}
}
