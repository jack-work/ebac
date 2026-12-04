package model

import "testing"

// A critic is a view only when it is a cache-driven github review critic
// with view set. RED if view alone, or a cache-driven critic without view,
// or a non-github critic with both, reads as a view.
func TestCacheViewNeedsViewAndACacheDrivenGitHubCritic(t *testing.T) {
	for _, c := range []struct {
		name string
		w    Critic
		want bool
	}{
		{"view of a cache", Critic{Mode: ModeReview, Cache: "gh-cache", View: true}, true},
		{"cache-driven, not a view", Critic{Mode: ModeReview, Cache: "gh-cache"}, false},
		{"view with no cache", Critic{Mode: ModeReview, View: true}, false},
		{"a keel critic with cache and view", Critic{Mode: ModeKeel, Cache: "gh-cache", View: true}, false},
	} {
		if got := c.w.CacheView(); got != c.want {
			t.Errorf("%s: CacheView %v, want %v", c.name, got, c.want)
		}
	}
}
