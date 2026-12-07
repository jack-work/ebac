package main

import (
	"context"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// --view needs a cache-driven critic (a view with no cache would read
// nothing at all); --cache "" clears the view with the cache. RED if a view
// is set on a critic with no cache, or survives its cache being cleared.
func TestAViewNeedsItsCache(t *testing.T) {
	w := &model.Critic{Name: "lf", Mode: model.ModeReview}
	if err := setView(w, true); err == nil || err.Error() != "--view: lf is not driven by a GitHub cache (set --cache first)" || w.View {
		t.Fatalf("view on a critic with no cache: err %v, view %v", err, w.View)
	}
	w.Cache = "gh-cache"
	if err := setView(w, true); err != nil || !w.View {
		t.Fatalf("view on a cache-driven critic: err %v, view %v", err, w.View)
	}
	if err := setCache(context.Background(), nil, w, ""); err != nil || w.Cache != "" || w.View {
		t.Fatalf("cache cleared: err %v, cache %q, view %v; want both cleared", err, w.Cache, w.View)
	}
}
