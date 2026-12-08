package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/plugin"
)

// #108: a review critic failed every round with 'plugin gh round: reply
// over 8388608 bytes': every PR read in full (bodies) in one reply. A round
// keeps the full reads that fit fullReadBudget; the rest carry their previous
// state, stay unprobed, and are read first next round. RED before #108: the
// round kept all four (a reply over the cap fails the whole round).
func TestFullReadsOverTheBudgetAreDeferredToTheNextRound(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")

	big := strings.Repeat("x", 100<<10)
	for n := 1; n <= 4; n++ {
		r.d.put(itoa(n)+".json", strings.Replace(prDoc(n, big, false), `"isResolved":false`, `"isResolved":true`, 1))
	}
	old := fullReadBudget
	fullReadBudget = 250 << 10 // two 100 KB PRs fit, a third does not
	defer func() { fullReadBudget = old }()

	rep := &plugin.Reply{}
	clock = func() time.Time { return t0.Add(time.Hour) }
	sts, errs := read(context.Background(), r.gh, r.w, snapOf(first), rep)
	clock = time.Now
	r.d.calls()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("PR %d: %v", i+1, err)
		}
	}
	if !sts[0].Threads["T1"].IsResolved || !sts[1].Threads["T2"].IsResolved {
		t.Fatal("the PRs inside the budget were not kept")
	}
	if sts[2] != first[2] || sts[3] != first[3] {
		t.Fatal("PRs 3 and 4 were kept past the budget; want their previous state carried")
	}
	if _, ok := r.w.Runtime.Probe["acme/widget#3"]; ok {
		t.Fatal("a deferred PR's probe was recorded: the next round would not read it")
	}
	if !strings.Contains(strings.Join(rep.Log, "\n"), "deferred 2 full read(s)") {
		t.Fatalf("no deferral log: %q", rep.Log)
	}

	// The next round reads the deferred PRs FIRST, though PRs 1 and 2 moved
	// again: 3 and 4 fit the budget, 1 and 2 wait (no starvation).
	for n := 1; n <= 2; n++ {
		r.d.put(itoa(n)+".json", prDoc(n, big, false))
	}
	next := r.round(snapOf(sts), t0.Add(2*time.Hour), withEdits("CALL 3,4,1,2 full")...)
	if !next[2].Threads["T3"].IsResolved || !next[3].Threads["T4"].IsResolved {
		t.Fatal("the deferred PRs were not read the next round")
	}
	if next[0] != sts[0] || next[1] != sts[1] {
		t.Fatal("PRs 1 and 2 were kept ahead of the deferred PRs")
	}
}

func itoa(n int) string { return string(rune('0' + n)) }

// 12-08: the deferral above happened AFTER the fetch, so a deferred PR was fetched (and its GraphQL points paid)
// only to be thrown away, every round while it stayed deferred (a 96-PR reviewer critic: 80 points a round, 61 PRs
// discarded). A PR whose previous state already puts the round over the budget is not asked at all. RED before:
// the second round asked "1,2,3,4 full".
func TestPRsTheBudgetWouldDeferAreNotFetched(t *testing.T) {
	r := newProbeRig(t)
	big := strings.Repeat("x", 100<<10)
	for n := 1; n <= 4; n++ {
		r.d.put(itoa(n)+".json", prDoc(n, big, false))
	}
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full") // 4 x 100 KB fit the 3 MB default
	old := fullReadBudget
	fullReadBudget = 250 << 10 // two 100 KB PRs fit, a third does not
	defer func() { fullReadBudget = old }()
	for n := 1; n <= 4; n++ {
		r.d.put(itoa(n)+".json", strings.Replace(prDoc(n, big, false), `"isResolved":false`, `"isResolved":true`, 1))
	}
	rep := &plugin.Reply{}
	clock = func() time.Time { return t0.Add(time.Hour) }
	sts, errs := read(context.Background(), r.gh, r.w, snapOf(first), rep)
	clock = time.Now
	var full []string
	for _, c := range r.d.calls() {
		if strings.HasSuffix(c, " full") {
			full = append(full, c)
		}
	}
	if strings.Join(full, "|") != "CALL 1,2 full" {
		t.Fatalf("full reads %q; want only the two that fit the budget (\"CALL 1,2 full\")", full)
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("PR %d: %v", i+1, err)
		}
	}
	if !sts[0].Threads["T1"].IsResolved || sts[2] != first[2] || sts[3] != first[3] {
		t.Fatal("want PRs 1-2 read, 3-4 carried")
	}
	if _, ok := r.w.Runtime.Probe["acme/widget#3"]; ok {
		t.Fatal("an unfetched PR's probe was recorded: the next round would not read it")
	}
	if !strings.Contains(strings.Join(rep.Log, "\n"), "deferred 2 full read(s)") {
		t.Fatalf("no deferral log: %q", rep.Log)
	}
}
