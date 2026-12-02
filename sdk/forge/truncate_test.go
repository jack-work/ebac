package forge

import (
	"context"
	"errors"
	"testing"
	"time"
)

// #121 incident replay: GHE cut a slow aliased read to HTTP 200 + 15 bytes
// ('{"data":{"repos'), and the whole round's batch failed on 'unexpected EOF'.
// A cut-short reply is now split like a server-side timeout: 7 PRs -> 3 + 4
// -> 1 + 2 and 2 + 2, every PR answered. RED before: every PR errs, no split.
func TestATruncatedReplyIsSplitInHalvesAndEveryPRAnswers(t *testing.T) {
	for _, scenario := range []string{"truncated-wide", "eof-wide"} {
		t.Run(scenario, func(t *testing.T) {
			g := fakeGH(t, scenario)
			refs := refsN(7)
			sts, errs := g.FetchPRs(context.Background(), refs)
			for i, err := range errs {
				if err != nil || sts[i] == nil {
					t.Fatalf("PR %d failed: %v", refs[i].Number, err)
				}
			}
			if s := g.Spent(); s.Splits != 3 || s.SplitDepth != 2 || s.Calls != 7 {
				t.Fatalf("splits %d depth %d calls %d, want 3, 2, 7 (7 -> 3/4 -> 1+2, 2+2)", s.Splits, s.SplitDepth, s.Calls)
			}
		})
	}
}

// A PR whose own reply is cut short even alone is named (ErrTruncated) and only
// it fails: the other PRs of its batch are answered.
func TestAOnePRTruncatedAloneFailsOnlyThatPR(t *testing.T) {
	g := fakeGH(t, "truncated-one")
	refs := refsN(5) // 100..104
	sts, errs := g.FetchPRs(context.Background(), refs)
	for i, err := range errs {
		if refs[i].Number == 103 {
			if !errors.Is(err, ErrTruncated) || sts[i] != nil {
				t.Fatalf("#103: err %v, state %v; want ErrTruncated and no state", err, sts[i])
			}
			continue
		}
		if err != nil || sts[i] == nil {
			t.Fatalf("PR %d failed beside the truncated one: %v", refs[i].Number, err)
		}
	}
}

// A body that is whole JSON is not a truncation: a rate limit refusal is still
// not split (TestARateLimitedBatchIsNotSplit), and an HTML error page gh
// printed with exit 0 counts as cut short (the spec: a 200 that is not whole JSON).
func TestAnUndecodableBodyIsErrTruncated(t *testing.T) {
	_, err := fakeGH(t, "nonjson").GraphQL(context.Background(), "query{ viewer{login} }")
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("err %v, want ErrTruncated", err)
	}
	_, err = fakeGH(t, "post-fail").GraphQL(context.Background(), "query{ viewer{login} }")
	if err == nil || errors.Is(err, ErrTruncated) {
		t.Fatalf("a gh failure (HTTP 502 on stderr) is %v, want an error that is not ErrTruncated", err)
	}
}

// slowClock makes every reply take step.
func slowClock(t *testing.T, step time.Duration) {
	t.Helper()
	orig := clock
	at := time.Date(2026, 12, 2, 10, 16, 32, 0, time.UTC)
	clock = func() time.Time { at = at.Add(step); return at }
	t.Cleanup(func() { clock = orig })
}

// A reply slower than 5 s halves the next round's full-read batch; a round
// with none grows it back one PR, never past PRBatch (10). Literal sizes.
func TestTheNextBatchHalvesAfterASlowReplyAndGrowsBackByOne(t *testing.T) {
	for _, c := range []struct {
		name string
		step time.Duration
		now  int
		want int
	}{
		{"slow from 10", 6 * time.Second, 10, 5},
		{"slow from 5", 6 * time.Second, 5, 2},
		{"slow from 1", 6 * time.Second, 1, 1},
		{"5 s is not slow", 5 * time.Second, 10, 10},
		{"fast from 5", time.Second, 5, 6},
		{"fast at 10", time.Second, 10, 10},
		{"unset is 10", time.Second, 0, 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			slowClock(t, c.step)
			g := fakeGH(t, "timeout-wide")
			g.SetPRBatch(c.now)
			if _, errs := g.ProbePRs(context.Background(), refsN(2)); errs[0] != nil {
				t.Fatal(errs[0])
			}
			if got := g.NextPRBatch(); got != c.want {
				t.Fatalf("next batch %d, want %d", got, c.want)
			}
		})
	}
}

// The round's batch is the one carried: 5 PRs read 2 to a query are 3 calls.
// RED if FetchPRs ignores SetPRBatch (1 call of 5).
func TestFetchPRsReadsWithTheCarriedBatch(t *testing.T) {
	g := fakeGH(t, "timeout-wide")
	g.SetPRBatch(2)
	_, errs := g.FetchPRs(context.Background(), refsN(5))
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if s := g.Spent(); s.Calls != 3 || s.Splits != 0 {
		t.Fatalf("calls %d splits %d, want 3 and 0", s.Calls, s.Splits)
	}
}
