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

// Only JSON that stops short is a truncation (#121 review N2): an HTML page gh
// printed with exit 0 is a plain decode error, never split (a 50-PR probe
// would cost 99 calls). A gh failure is not one either.
func TestAnHTMLBodyIsNotATruncation(t *testing.T) {
	_, err := fakeGH(t, "nonjson").GraphQL(context.Background(), "query{ viewer{login} }")
	if err == nil || errors.Is(err, ErrTruncated) || err.Error() != "decode graphql: invalid character '<' looking for beginning of value" {
		t.Fatalf("err %v, want a plain decode error", err)
	}
	_, err = fakeGH(t, "post-fail").GraphQL(context.Background(), "query{ viewer{login} }")
	if err == nil || errors.Is(err, ErrTruncated) {
		t.Fatalf("a gh failure (HTTP 502 on stderr) is %v, want an error that is not ErrTruncated", err)
	}
}

func TestCutJSON(t *testing.T) {
	for body, want := range map[string]bool{
		`{"data":{"repos`:              true, // the measured 15 bytes
		"":                             true,
		"  \n":                         true,
		`<html>502 Bad Gateway</html>`: false,
		`not json`:                     false,
	} {
		if got := cutJSON([]byte(body)); got != want {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}

// gh's "unexpected EOF" reading a cut reply is a truncation; the same words
// inside this process's own deadline ("gh timed out after ...") are not
// (#121 review: GitHub hung, halves would hang as long).
func TestTruncatedRun(t *testing.T) {
	for msg, want := range map[string]bool{
		"gh api graphql -f query=<6560 B>: unexpected EOF": true,
		"gh timed out after 90s: unexpected EOF":           false,
		"gh: Bad Gateway (HTTP 502)":                       false,
	} {
		if got := truncatedRun(errString(msg)); got != want {
			t.Errorf("%q: %v, want %v", msg, got, want)
		}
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

// A full-read reply slower than 5 s halves the next round's full-read batch;
// a round with none grows it back one PR, never past PRBatch (10). The probe's
// batch is untouched by a slow full read. Literal sizes.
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
			if _, errs := g.FetchPRs(context.Background(), refsN(2)); errs[0] != nil {
				t.Fatal(errs[0])
			}
			if got := g.NextPRBatch(); got != c.want {
				t.Fatalf("next full batch %d, want %d", got, c.want)
			}
			if got := g.NextProbeBatch(); got != 50 {
				t.Fatalf("next probe batch %d after a full read only, want 50", got)
			}
		})
	}
}

// #121 review B1: a slow PROBE (the 50-PR read the incident's reply sizes
// match) halves the probe's batch, not the full read's; a fast one grows it
// back by 5 up to ProbeBatch (50). RED if one timer drives both (the full read
// pinned at 1 while the probe keeps truncating).
func TestASlowProbeHalvesTheProbeBatchNotTheFullRead(t *testing.T) {
	for _, c := range []struct {
		name      string
		step      time.Duration
		now, want int
	}{
		{"slow from 50", 6 * time.Second, 50, 25},
		{"slow from 1", 6 * time.Second, 1, 1},
		{"fast from 25", time.Second, 25, 30},
		{"fast from 48", time.Second, 48, 50},
		{"unset is 50", time.Second, 0, 50},
	} {
		t.Run(c.name, func(t *testing.T) {
			slowClock(t, c.step)
			g := fakeGH(t, "timeout-wide")
			g.SetProbeBatch(c.now)
			if _, errs := g.ProbePRs(context.Background(), refsN(2)); errs[0] != nil {
				t.Fatal(errs[0])
			}
			if got := g.NextProbeBatch(); got != c.want {
				t.Fatalf("next probe batch %d, want %d", got, c.want)
			}
			if got := g.NextPRBatch(); got != 10 {
				t.Fatalf("next full batch %d after a probe only, want 10", got)
			}
		})
	}
}

// The round's probe batch is the one carried: 5 PRs probed 2 to a query are 3
// calls. RED if ProbePRs keeps 50 to a query.
func TestProbePRsReadsWithTheCarriedProbeBatch(t *testing.T) {
	g := fakeGH(t, "timeout-wide")
	g.SetProbeBatch(2)
	if _, errs := g.ProbePRs(context.Background(), refsN(5)); errs[0] != nil {
		t.Fatal(errs[0])
	}
	if s := g.Spent(); s.Calls != 3 || s.Splits != 0 {
		t.Fatalf("calls %d splits %d, want 3 and 0", s.Calls, s.Splits)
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
