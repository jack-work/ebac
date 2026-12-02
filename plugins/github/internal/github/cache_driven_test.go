package github

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/gluck/ebac/sdk/forge/forgetest"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// #107: a cache-driven critic's woken round reads ONLY the woken PRs (and a
// PR it never read), carries the rest, never runs discovery, and a woken PR
// it did not hold joins it. RED if it reads every PR, discovers, or drops a
// woken PR.
func TestAWokenCacheDrivenRoundReadsOnlyTheWokenPRs(t *testing.T) {
	d := newPRDir(t)
	for n := 1; n <= 5; n++ {
		d.put(fmt.Sprintf("%d.json", n), prDoc(n, "hi", false))
	}
	gh := forgetest.FakeGH(t, "prs-dir")
	w := model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 2, 3, 4),
		DiscoverRepo: "acme/widget", DiscoverAuthor: "a"}
	sts, _ := gh.FetchPRs(context.Background(), refs(1, 2, 3, 4))
	prev := snapOf(sts)
	d.calls()
	rep := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w, Snapshot: prev,
		Wake: []string{"acme/widget#2", "acme/widget#5"}}, "me", rep)
	calls := d.calls()
	if strings.Join(calls, "|") != "CALL 2,5 full" {
		t.Fatalf("calls %q; want only the woken PRs 2 and 5 read (no discovery, no probe)", calls)
	}
	if rep.Critic == nil || len(rep.Critic.PRs) != 5 {
		t.Fatalf("PR 5 (woken, new) did not join: %+v", rep.Critic)
	}
	if rep.Snapshot == nil || len(rep.Snapshot.PRs) != 5 || rep.Snapshot.PRs[model.MakePRKey("acme", "widget", 1)] == nil {
		t.Fatalf("the unwoken PRs must carry their state: %+v", rep.Snapshot)
	}
}

// #107: without wake keys (ebacd's catch-up round) a cache-driven critic
// reads all its PRs but still never runs discovery. RED if it discovers.
func TestACacheDrivenCatchUpReadsAllButNeverDiscovers(t *testing.T) {
	d := newPRDir(t)
	for n := 1; n <= 2; n++ {
		d.put(fmt.Sprintf("%d.json", n), prDoc(n, "hi", false))
	}
	gh := forgetest.FakeGH(t, "prs-dir")
	w := model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 2),
		DiscoverRepo: "acme/widget", DiscoverAuthor: "a"}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w}, "me", &plugin.Reply{})
	for _, c := range d.calls() {
		if !strings.HasPrefix(c, "CALL 1,2 ") {
			t.Fatalf("calls %q; want only the reads of PRs 1 and 2 (no discovery)", c)
		}
	}
}

// Review I1: a woken PR whose read fails (transiently: not gone) is woken
// again RetryWoken later (Reply.Rewake); nothing else would read it. RED if
// the failure is dropped.
func TestAFailedWokenReadIsWokenAgain(t *testing.T) {
	d := newPRDir(t)
	d.put("1.json", prDoc(1, "hi", false))
	d.put("7.json", `{"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query"}]}`) // transient, not gone
	gh := forgetest.FakeGH(t, "prs-dir")
	w := model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 7)}
	sts, _ := gh.FetchPRs(context.Background(), refs(1))
	prev := snapOf(sts)
	d.calls()
	rep := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w, Snapshot: prev, Wake: []string{"acme/widget#7"}}, "me", rep)
	if rep.Rewake["acme/widget#7"] == "" || rep.Rewake["acme/widget#1"] != "" {
		t.Fatalf("rewake %v; want only the failed woken PR 7", rep.Rewake)
	}
}

// r2 B1: a woken PR that is GONE (not found) is not re-woken; after
// prGoneAfter woken rounds it retires and pages the seat ONCE, and a later
// wake for it neither re-adds nor re-fetches it. RED if it re-wakes, pages
// again, or comes back.
func TestAGoneWokenPRRetiresOnceAndNeverComesBack(t *testing.T) {
	d := newPRDir(t)
	d.put("1.json", prDoc(1, "hi", false))
	gh := forgetest.FakeGH(t, "prs-dir")
	w := model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 7)}
	sts, _ := gh.FetchPRs(context.Background(), refs(1))
	prev := snapOf(sts)
	d.calls()
	pages := 0
	for i := 0; i < prGoneAfter+2; i++ {
		rep := &plugin.Reply{}
		round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w, Snapshot: prev, Wake: []string{"acme/widget#7"}}, "me", rep)
		if rep.Rewake["acme/widget#7"] != "" {
			t.Fatalf("round %d re-woke a gone PR: %v", i+1, rep.Rewake)
		}
		for _, m := range rep.Wake {
			if strings.Contains(m, "gone") {
				pages++
			}
		}
		if rep.Critic != nil {
			w = *rep.Critic
		}
		if rep.Snapshot != nil {
			prev = rep.Snapshot
		}
	}
	if pages != 1 {
		t.Fatalf("paged %d times, want once", pages)
	}
	for _, p := range w.PRs {
		if p.Number == 7 {
			t.Fatalf("the gone PR came back: %v", w.PRs)
		}
	}
	calls := d.calls()
	if n := strings.Count(strings.Join(calls, "|"), "7"); n != prGoneAfter {
		t.Fatalf("fetched the gone PR %d times (%q), want %d", n, calls, prGoneAfter)
	}
}
