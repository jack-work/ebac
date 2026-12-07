package main

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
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
	cw.Sync([]*model.Critic{cache, ledger, fast, other, poller}) // the first listing: every child is new (woken once)
	cw.Wait()
	cw.Moved("gh-cache", "widget-pr-4321")
	cw.Moved("gh-cache", "widget-pr-200")
	cw.Wait()
	want := []string{"fast-review acme/widget#200", "fast-review acme/widget#200", "ledger-front acme/widget#4321", "ledger-front acme/widget#4321"}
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

// Review B1: a child that appears in a later listing (a new PR: its birth
// write landed before any follow could see it) wakes the critics that take
// it, once; a child already seen does not wake again on a listing. RED if a
// new quiet PR never joins, or every listing wakes every child.
func TestANewCacheChildWakesItsCriticsOnce(t *testing.T) {
	cache := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	cache.Runtime.Children = map[string]string{"widget-pr-1": "@e1"}
	ledger := &model.Critic{Name: "ledger-front", Mode: model.ModeReview, Cache: "gh-cache", DiscoverRepo: "acme/widget", DiscoverAuthor: "alice"}
	cw, l := cwRig(map[string]string{
		"@e1": `{"kind":"pr","number":1,"url":"https://ghe.example.com/acme/widget/pull/1","author":"alice"}`,
		"@e2": `{"kind":"pr","number":2,"url":"https://ghe.example.com/acme/widget/pull/2","author":"alice"}`,
	})
	cw.Sync([]*model.Critic{cache, ledger})
	cw.Wait()
	cache2 := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	cache2.Runtime.Children = map[string]string{"widget-pr-1": "@e1", "widget-pr-2": "@e2"}
	cw.Sync([]*model.Critic{cache2, ledger})
	cw.Wait()
	cw.Sync([]*model.Critic{cache2, ledger})
	cw.Wait()
	want := []string{"ledger-front acme/widget#1", "ledger-front acme/widget#2"}
	if got := l.got(); !slices.Equal(got, want) {
		t.Fatalf("woke %q, want %q (each child once, when first listed)", got, want)
	}
}

// #137: a moved cache PR wakes a goal beat of that cache only when the PR is
// on the goal list it last read; never a goal beat of another cache, one that
// has not read a list yet, or for an unlisted PR. RED if any of these is wrong.
func TestAMovedGoalPRWakesItsGoalBeatOnly(t *testing.T) {
	cache := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	cache.Runtime.Children = map[string]string{"widget-pr-101": "@e1", "widget-pr-202": "@e2"}
	beat := &model.Critic{Name: "goal-beat-seat", Source: model.SourceGoalBeat, Cache: "gh-cache", Maintainer: "@000000a1", DiscoverRepo: "acme/widget"}
	beat.Runtime.GoalBeat = &model.GoalBeatState{Listed: []int{101}}
	fresh := &model.Critic{Name: "goal-beat-fresh", Source: model.SourceGoalBeat, Cache: "gh-cache", Maintainer: "@000000a2", DiscoverRepo: "acme/widget"}
	other := &model.Critic{Name: "goal-beat-other", Source: model.SourceGoalBeat, Cache: "elsewhere", Maintainer: "@000000a3", DiscoverRepo: "acme/widget"}
	other.Runtime.GoalBeat = &model.GoalBeatState{Listed: []int{101, 202}}
	cw, l := cwRig(map[string]string{
		"@e1": `{"kind":"pr","number":101,"url":"https://ghe.example.com/acme/widget/pull/101","author":"someone"}`,
		"@e2": `{"kind":"pr","number":202,"url":"https://ghe.example.com/acme/widget/pull/202","author":"someone"}`,
	})
	cw.Sync([]*model.Critic{cache, beat, fresh, other}) // first listing: each child counts as moved once
	cw.Wait()
	cw.Moved("gh-cache", "widget-pr-101")
	cw.Moved("gh-cache", "widget-pr-202")
	cw.Wait()
	want := []string{"goal-beat-seat acme/widget#101", "goal-beat-seat acme/widget#101"}
	if got := l.got(); !slices.Equal(got, want) {
		t.Fatalf("woke %q, want %q", got, want)
	}
}
