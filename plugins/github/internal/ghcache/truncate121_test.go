package ghcache

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/forge"
)

// elevenOurs is world(t) with 11 open PRs of ours (200001..200011) that all
// read deep this round: one deep call of 10 and one of 1 at DeepBatch.
func elevenOurs(t *testing.T) *fakeGH {
	t.Helper()
	gh := world(t)
	base := gh.prs["example-org/example-repo"][905200]
	var ns []int
	for i := 1; i <= 11; i++ {
		pr := *base
		pr.Number = 200000 + i
		gh.prs["example-org/example-repo"][pr.Number] = &pr
		ns = append(ns, pr.Number)
	}
	gh.search["repo:example-org/example-repo is:pr is:open author:user-o"] = ns
	return gh
}

// deepPRs is how many PRs a deep query asks.
func deepPRs(q string) int { return strings.Count(q, "){...D}") }

// truncated is the error forge returns for the #121 reply: HTTP 200 whose body
// stopped after 15 bytes.
var truncated = fmt.Errorf("%w (15 bytes): decode graphql: unexpected end of JSON input", forge.ErrTruncated)

// #121 incident replay: a deep read GHE cuts short is asked again in halves,
// down to what GHE answers whole, and every entity is written this round.
// RED before: the 10-PR part is 'read again next round' and only 1 form is written.
func TestATruncatedDeepReadIsSplitInHalvesAndTheRoundWritesAll(t *testing.T) {
	gh := elevenOurs(t)
	gh.failGQL = func(q string) error {
		if deepPRs(q) > 3 {
			return truncated
		}
		return nil
	}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	log := strings.Join(r.Log, "\n")
	if len(r.Forms) != 11 {
		t.Fatalf("%d writes, want 11; log:\n%s", len(r.Forms), log)
	}
	for _, want := range []string{
		"deep read of 10 PR(s): reply truncated: split into 5 + 5",
		"deep read of 5 PR(s): reply truncated: split into 2 + 3",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("log lacks %q:\n%s", want, log)
		}
	}
}

// An entity whose reply is cut short even alone is named and read again next
// round; the other entities of its batch are written this round.
func TestOneEntityTruncatedAloneIsNamedAndTheRestWritten(t *testing.T) {
	gh := elevenOurs(t)
	gh.failGQL = func(q string) error {
		if strings.Contains(q, "pullRequest(number:200003){...D}") {
			return truncated
		}
		return nil
	}
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	log := strings.Join(r.Log, "\n")
	if len(r.Forms) != 10 {
		t.Fatalf("%d writes, want 10; log:\n%s", len(r.Forms), log)
	}
	for _, f := range r.Forms {
		if f.Key == "example-repo-pr-200003" {
			t.Fatal("the truncated PR was written")
		}
	}
	if want := "deep read of 1 PR(s): example-repo-pr-200003: reply truncated (read again next round)"; !strings.Contains(log, want) {
		t.Fatalf("log lacks %q:\n%s", want, log)
	}
	if e := r.State.Entities["example-repo-pr-200003"]; e == nil || !e.Redo {
		t.Fatalf("example-repo-pr-200003: %+v, want Redo", e)
	}
}

// A non-truncation failure is not split: the whole part is read again next
// round, as before (a split would only spend more on a rate limit or a 502).
func TestAFailedDeepReadThatIsNotATruncationIsNotSplit(t *testing.T) {
	gh := elevenOurs(t)
	gh.failGQL = func(q string) error {
		if deepPRs(q) > 0 {
			return fmt.Errorf("graphql: API rate limit exceeded")
		}
		return nil
	}
	c, ttl := cfg(t, hotAuthor)
	r, calls := round(t, gh, State{}, c, ttl, t0)
	if len(r.Forms) != 0 || calls != 3 || strings.Contains(strings.Join(r.Log, "\n"), "split into") {
		t.Fatalf("writes %d calls %d (want 0 and 1 marks + 2 deep); log %q", len(r.Forms), calls, r.Log)
	}
}

// stepClock makes every deep read take step.
func stepClock(t *testing.T, step time.Duration) {
	t.Helper()
	orig := replyClock
	at := t0
	replyClock = func() time.Time { at = at.Add(step); return at }
	t.Cleanup(func() { replyClock = orig })
}

// A deep read slower than 5 s halves the next round's deep batch (10 -> 5),
// and that round reads in fives (11 PRs: 3 deep calls) then grows it by one.
func TestASlowDeepReadHalvesTheNextRoundsBatchThenGrowsBack(t *testing.T) {
	gh := elevenOurs(t)
	c, ttl := cfg(t, hotAuthor)
	stepClock(t, 6*time.Second)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if r.State.DeepBatch != 5 || !strings.Contains(strings.Join(r.Log, "\n"), "deep read batch 10 -> 5 next round") {
		t.Fatalf("batch %d, log %q; want 5", r.State.DeepBatch, r.Log)
	}
	stepClock(t, time.Second)
	st := r.State
	for _, e := range st.Entities {
		e.Redo = true // read all 11 deep again
	}
	before := len(gh.calls)
	r, _ = round(t, gh, st, c, ttl, t0.Add(HotEvery))
	deep := 0
	for _, q := range gh.calls[before:] {
		if n := deepPRs(q); n > 0 {
			deep++
			if n > 5 {
				t.Fatalf("a deep call of %d PRs at batch 5", n)
			}
		}
	}
	if deep != 3 || r.State.DeepBatch != 6 {
		t.Fatalf("%d deep calls (want 3), next batch %d (want 6)", deep, r.State.DeepBatch)
	}
}
