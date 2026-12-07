package ghcache

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// #71gg D3 (12-04): the entity cap is the core's MaxChildren, raised 100 -> 160 so the work CONFORM apply
// (~+55 forms) and waiting creates fit. RED at MaxChildren 100: max 160 is refused, so a config-only
// raise breaks the cache.
func TestD3MaxMayBe160AndNotMore(t *testing.T) {
	if model.MaxChildren != 160 {
		t.Fatalf("model.MaxChildren %d, want 160", model.MaxChildren)
	}
	if _, _, err := ParseConfig([]byte(`{"repos":["a/b"],"rules":[{"author":["a"]}],"max":160}`)); err != nil {
		t.Fatalf("max 160 refused: %v", err)
	}
	if _, _, err := ParseConfig([]byte(`{"repos":["a/b"],"rules":[{"author":["a"]}],"max":161}`)); err == nil ||
		!strings.Contains(err.Error(), "want 1-160") {
		t.Fatalf("max 161: %v (want refused, 'want 1-160')", err)
	}
}

// The live shape plus the CONFORM forms: 57 open issues of ours + 48 held PRs + 55 new open PRs = 160 at max 160:
// every new PR admitted in one round, none "not tracked", and the core accepts the round's reply (w.run fails the
// test if it refuses it). The state of 160 entities stays under MaxState, or alarms over-bound.state.
func TestD3AtMax160OneRoundAdmits160AndTheCoreAcceptsTheReply(t *testing.T) {
	now := time.Date(2026, 12, 4, 5, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 48), fresh: seq(200, 55), ours: seq(500, 57), max: 160, ttl: 24 * time.Hour}, now)
	r := w.run(t, now, false)
	if len(w.kids) != 160 {
		t.Fatalf("forms %d after one round, want 160: log %v", len(w.kids), r.Log)
	}
	for _, n := range seq(200, 55) {
		if _, ok := w.kids[ChildKey(capRepo, n)]; !ok {
			t.Fatalf("new PR %d not admitted at max 160: log %v", n, r.Log)
		}
	}
	if strings.Contains(strings.Join(r.Log, "\n"), "not tracked") {
		t.Fatalf("a PR was refused under max 160: %s", strings.Join(r.Log, "\n"))
	}
	if n := len(mustJSON(w.st)); n > MaxState {
		t.Fatalf("state of 160 entities %d B past MaxState %d", n, MaxState)
	}
	t.Logf("state of 160 entities: %d B (MaxState %d)", len(mustJSON(w.st)), MaxState)
}
