package forge

import (
	"context"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func refsN(n int) []model.PRRef {
	out := make([]model.PRRef, n)
	for i := range out {
		out[i] = model.PRRef{Owner: "acme", Repo: "widget", Number: 100 + i}
	}
	return out
}

// #97: a probe of many PRs that GitHub fails on its side ("Something went
// wrong ... timeout") is asked again in halves down to what GitHub answers, so
// no PR fails and the critic's snapshot does not freeze. RED before the split:
// every PR errs.
func TestABatchGitHubTimedOutIsSplitNotFailed(t *testing.T) {
	g := fakeGH(t, "timeout-wide")
	refs := refsN(7)
	fps, errs := g.ProbePRs(context.Background(), refs)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("PR %d failed: %v", refs[i].Number, err)
		}
		if fps[i] == "" {
			t.Fatalf("PR %d: no fingerprint", refs[i].Number)
		}
	}
	s := g.Spent()
	if s.Splits == 0 || s.SplitDepth < 2 {
		t.Fatalf("splits %d depth %d, want >0 and >=2 (7 -> 3/4 -> 1-2)", s.Splits, s.SplitDepth)
	}
	sts, ferrs := g.FetchPRs(context.Background(), refs)
	for i, err := range ferrs {
		if err != nil || sts[i] == nil {
			t.Fatalf("full read of PR %d failed: %v", refs[i].Number, err)
		}
	}
}

// A rate-limited batch is never split: splitting would only spend more.
func TestARateLimitedBatchIsNotSplit(t *testing.T) {
	g := fakeGH(t, "ratelimit-wide")
	_, errs := g.ProbePRs(context.Background(), refsN(7))
	for _, err := range errs {
		if err == nil {
			t.Fatal("a rate-limited probe answered")
		}
	}
	if s := g.Spent(); s.Splits != 0 || s.Calls != 1 {
		t.Fatalf("splits %d calls %d, want 0 and 1", s.Splits, s.Calls)
	}
}

func TestServerTimedOut(t *testing.T) {
	for msg, want := range map[string]bool{
		"gh: Something went wrong while executing your query ... This may be the result of a timeout": true,
		"gh: Bad Gateway (HTTP 502)":             true,
		"gh: Gateway Timeout (HTTP 504)":         true,
		"gh timed out after 90s":                 false, // a local timeout: GitHub hung, halves would hang too
		"gh: API rate limit exceeded (HTTP 403)": false,
		"gh: Validation Failed (HTTP 422)":       false,
	} {
		if got := serverTimedOut(errString(msg)); got != want {
			t.Errorf("%q: %v, want %v", msg, got, want)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }
