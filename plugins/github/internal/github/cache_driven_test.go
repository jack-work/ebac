package github

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// goneRig drives PR 7 of a cache-driven critic through rounds whose ONLY
// wakes are the first one ebacd sends and those the code itself schedules
// (Reply.Rewake, the scheduler's WakeAt); a round with no scheduled wake
// ends the run. answer(n) is PR 7's file for read n (1-based): "" = gone.
type goneRig struct {
	t                    *testing.T
	d                    *prDir
	w                    model.Critic
	prev                 *model.Snapshot
	pages, rounds, reads int
}

func newGoneRig(t *testing.T) *goneRig {
	d := newPRDir(t)
	d.put("1.json", prDoc(1, "hi", false))
	gh := forgetest.FakeGH(t, "prs-dir")
	sts, _ := gh.FetchPRs(context.Background(), refs(1))
	d.calls()
	return &goneRig{t: t, d: d, w: model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", PRs: refs(1, 7)}, prev: snapOf(sts)}
}

func (r *goneRig) run(answer func(n int) string, max int) {
	gh := forgetest.FakeGH(r.t, "prs-dir")
	wake := []string{"acme/widget#7"} // the one wake ebacd sends
	for len(wake) > 0 && r.rounds < max {
		r.rounds++
		if a := answer(r.reads + 1); a != "" {
			r.d.put("7.json", a)
		} else {
			os.Remove(filepath.Join(r.d.dir, "7.json"))
		}
		rep := &plugin.Reply{}
		round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: r.w, Snapshot: r.prev, Wake: wake}, "me", rep)
		for _, m := range rep.Wake {
			if strings.Contains(m, "gone") {
				r.pages++
			}
		}
		if rep.Critic != nil {
			r.w = *rep.Critic
		}
		if rep.Snapshot != nil {
			r.prev = rep.Snapshot
		}
		r.reads += strings.Count(strings.Join(r.d.calls(), "|"), "7")
		wake = nil
		for k := range rep.Rewake {
			wake = append(wake, k)
		}
	}
}

func (r *goneRig) holds7() bool {
	for _, p := range r.w.PRs {
		if p.Number == 7 {
			return true
		}
	}
	return false
}

const transient = `{"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query"}]}`

// The gone-PR state machine (item107-gone-pr-states.md), one row per
// transition, no injected wakes. RED if a gone PR is never retired, pages
// twice, comes back, or a recovering or transiently failing PR is retired.
func TestGonePRStates(t *testing.T) {
	ok := prDoc(7, "hi", false)
	t.Run("404x3 retires once, pages once, then nothing", func(t *testing.T) {
		r := newGoneRig(t)
		r.run(func(int) string { return "" }, 13)
		if r.reads != prGoneAfter || r.pages != 1 || r.holds7() || r.rounds != prGoneAfter {
			t.Fatalf("reads %d pages %d rounds %d holds %v; want %d reads, 1 page, retired", r.reads, r.pages, r.rounds, r.holds7(), prGoneAfter)
		}
		if !slices.Contains(r.w.Runtime.GoneRetired, "acme/widget#7") {
			t.Fatalf("not recorded retired: %v", r.w.Runtime.GoneRetired)
		}
		if r.w.AddPR(refs(7)[0]) {
			t.Fatal("AddPR took a retired-gone PR back")
		}
		if got := wokenPRs(&r.w, []string{"acme/widget#7"}, &plugin.Reply{}); got[model.MakePRKey("acme", "widget", 7)] {
			t.Fatal("a wake for a retired-gone PR is still woken")
		}
		// ten more rounds (no wake is scheduled, so none is woken: the catch-up shape): no read of 7, no page
		gh := forgetest.FakeGH(t, "prs-dir")
		for i := 0; i < 10; i++ {
			rep := &plugin.Reply{}
			round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: r.w, Snapshot: r.prev}, "me", rep)
			for _, m := range rep.Wake {
				if strings.Contains(m, "gone") {
					t.Fatalf("paged again: %s", m)
				}
			}
			if rep.Critic != nil {
				r.w = *rep.Critic
			}
		}
		for _, c := range r.d.calls() {
			if strings.Contains(c, "7") {
				t.Fatalf("read the retired PR again: %q", c)
			}
		}
	})
	t.Run("404 then ok is live again", func(t *testing.T) {
		r := newGoneRig(t)
		r.run(func(n int) string {
			if n == 1 {
				return ""
			}
			return ok
		}, 13)
		if r.pages != 0 || !r.holds7() || r.w.Runtime.GoneStreak["acme/widget#7"] != 0 || r.reads != 2 {
			t.Fatalf("pages %d holds %v streak %v reads %d", r.pages, r.holds7(), r.w.Runtime.GoneStreak, r.reads)
		}
	})
	t.Run("404 404 then ok is live again", func(t *testing.T) {
		r := newGoneRig(t)
		r.run(func(n int) string {
			if n <= 2 {
				return ""
			}
			return ok
		}, 13)
		if r.pages != 0 || !r.holds7() || r.w.Runtime.GoneStreak["acme/widget#7"] != 0 || r.reads != 3 {
			t.Fatalf("pages %d holds %v streak %v reads %d", r.pages, r.holds7(), r.w.Runtime.GoneStreak, r.reads)
		}
	})
	t.Run("another error x5 is never retired", func(t *testing.T) {
		r := newGoneRig(t)
		r.run(func(int) string { return transient }, 5)
		if r.pages != 0 || !r.holds7() || r.reads != 5 {
			t.Fatalf("pages %d holds %v reads %d; want 5 re-woken reads, never retired", r.pages, r.holds7(), r.reads)
		}
	})
}
