package ghcache

import (
	"strings"
	"testing"
)

// #71ee: GitHub's review decision and latest opinionated reviews arrive only on a deep read, so a PR whose marks
// never move after the upgrade keeps a form without them. A state written by an older deep read (Epoch below
// DeepEpoch) reads every tracked PR deep once (why "epoch"), at most EpochPerRound a round, then never again.
// RED if a first read stores no epoch 2, a stale PR is never re-read, the cap is passed, or a PR is re-read twice.
func TestAnOlderDeepReadIsRedoneOncePerPR(t *testing.T) {
	gh := world(t)
	c, ttl := cfg(t, hotAuthor)
	r, _ := round(t, gh, State{}, c, ttl, t0)
	if len(r.State.Entities) != 2 {
		t.Fatalf("tracked %d, want 2", len(r.State.Entities))
	}
	for k, e := range r.State.Entities {
		if b := gh.caches[k]; !strings.Contains(string(b), `"epoch":2`) { // literal oracle: the stored epoch (#116: 2), on its form's cache (#71gg D1)
			t.Fatalf("%s: a first deep read stores %s, want epoch 2", k, b)
		}
		e.Epoch = 1 // as the ebac before #116 wrote it (threads cut at the first 50)
	}
	defer func(old int) { EpochPerRound = old }(EpochPerRound)
	EpochPerRound = 1
	at := t0.Add(HotEvery)
	seen := map[int]bool{}
	for i := 0; i < 2; i++ {
		r, _ = round(t, gh, r.State, c, ttl, at)
		at = at.Add(HotEvery)
		got := whys(r)
		if len(got) != 1 {
			t.Fatalf("round %d: deep %v, want exactly one epoch re-read", i, got)
		}
		for n, w := range got {
			if w != "epoch" || seen[n] {
				t.Fatalf("round %d: #%d read deep as %q (seen before: %v)", i, n, w, seen[n])
			}
			seen[n] = true
		}
	}
	r, _ = round(t, gh, r.State, c, ttl, at)
	if len(r.Telemetry.Deep) != 0 {
		t.Fatalf("after the catch-up: deep %v, want none", whys(r))
	}
	for k, e := range r.State.Entities {
		if e.Epoch != DeepEpoch {
			t.Fatalf("%s: epoch %d after its re-read", k, e.Epoch)
		}
	}
}
