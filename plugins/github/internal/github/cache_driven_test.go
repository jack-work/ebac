package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/forge/forgetest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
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

// #107 ruling (b), row 1: a gone PR with NO wakes is read on the critic's
// cadence and retired by 404 x prGoneAfter, paging the seat once; it never
// comes back. RED if it is not retired, pages twice, or is re-added.
func TestAGonePRWithNoWakesRetiresOnTheCadence(t *testing.T) {
	d := newPRDir(t)
	d.put("1.json", prDoc(1, "hi", false))
	gh := forgetest.FakeGH(t, "prs-dir")
	w := model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 7)}
	var prev *model.Snapshot
	pages := 0
	for i := 0; i < prGoneAfter+3; i++ { // cadence rounds: no wake keys
		rep := &plugin.Reply{}
		round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w, Snapshot: prev}, "me", rep)
		pages += gonePages(rep)
		if rep.Critic != nil {
			w = *rep.Critic
		}
		if rep.Snapshot != nil {
			prev = rep.Snapshot
		}
	}
	if pages != 1 || holds(w, 7) || !slices.Contains(w.Runtime.GoneRetired, "acme/widget#7") || w.AddPR(refs(7)[0]) {
		t.Fatalf("pages %d holds %v retired %v: want retired once, paged once, never taken back", pages, holds(w, 7), w.Runtime.GoneRetired)
	}
	if got := wokenPRs(&w, []string{"acme/widget#7"}, &plugin.Reply{}); got[model.MakePRKey("acme", "widget", 7)] {
		t.Fatal("a wake for a retired-gone PR is still woken")
	}
}

// #107 ruling (b), row 2: sibling wakes never touch a gone PR: its streak
// neither advances nor resets in a round that does not read it, and it is
// not read there. RED if a sibling's wake reads it or moves its streak.
func TestSiblingWakesNeverTouchAGonePR(t *testing.T) {
	d := newPRDir(t)
	d.put("1.json", prDoc(1, "hi", false))
	gh := forgetest.FakeGH(t, "prs-dir")
	w := model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 7)}
	rep := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w}, "me", rep) // a cadence read: 7 gone once
	w, prev := *rep.Critic, rep.Snapshot
	if w.Runtime.GoneStreak["acme/widget#7"] != 1 {
		t.Fatalf("setup: streak %v", w.Runtime.GoneStreak)
	}
	d.calls()
	for i := 0; i < 5; i++ { // sibling-only wakes within the cadence
		rep := &plugin.Reply{}
		round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: w, Snapshot: prev, Wake: []string{"acme/widget#1"}}, "me", rep)
		w, prev = *rep.Critic, rep.Snapshot
	}
	if w.Runtime.GoneStreak["acme/widget#7"] != 1 || !holds(w, 7) {
		t.Fatalf("sibling wakes moved the gone PR: streak %v holds %v", w.Runtime.GoneStreak, holds(w, 7))
	}
	for _, c := range d.calls() {
		if strings.Contains(c, "7") {
			t.Fatalf("a sibling's wake read the gone PR: %q", c)
		}
	}
}

func gonePages(rep *plugin.Reply) int {
	n := 0
	for _, m := range rep.Wake {
		if strings.Contains(m, "gone") {
			n++
		}
	}
	return n
}

func holds(w model.Critic, n int) bool {
	for _, p := range w.PRs {
		if p.Number == n {
			return true
		}
	}
	return false
}
