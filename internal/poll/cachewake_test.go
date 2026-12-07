package poll

import (
	"context"
	"slices"
	"testing"

	"github.com/jack-work/ebac/internal/wake"
	"github.com/jack-work/ebac/sdk/model"
)

// #107: a cache-driven critic's round carries its wake keys (the PRs to
// read) to the plugin; a plain review critic's never does. RED if the keys
// are dropped for the one, or passed to the other.
func TestACacheDrivenRoundCarriesItsWakeKeys(t *testing.T) {
	ctx := wake.With(context.Background(), []string{"acme/widget#1"})
	driven := &model.Critic{Name: "d", Mode: model.ModeReview, Cache: "gh-cache"}
	plain := &model.Critic{Name: "p", Mode: model.ModeReview}
	if got := roundWake(ctx, driven); !slices.Equal(got, []string{"acme/widget#1"}) {
		t.Fatalf("cache-driven: %v", got)
	}
	if got := roundWake(ctx, plain); got != nil {
		t.Fatalf("plain review critic got wake keys %v", got)
	}
	if got := roundWake(ctx, &model.Critic{Name: "c", Source: model.SourceGHCache}); len(got) != 1 {
		t.Fatalf("the cache itself lost its write-only keys: %v", got)
	}
}
