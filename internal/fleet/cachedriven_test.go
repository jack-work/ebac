package fleet

import (
	"testing"
	"time"

	"github.com/gluck/ebac/internal/sched"
	"github.com/gluck/ebac/sdk/model"
)

// #107: a cache-driven critic has no cadence, so it is never "late"; the
// same critic polling itself is. RED if the cache-driven one shows late.
func TestACacheDrivenCriticIsNeverLate(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
	beat := &sched.Beat{At: now, Critics: map[string]sched.Entry{"c": {Last: now.Add(-24 * time.Hour)}}}
	polling := &model.Critic{Name: "c", Mode: model.ModeReview, EverySec: 600}
	if lateBy(polling, beat, now) == 0 {
		t.Fatal("control: a polling critic a day past its round must be late")
	}
	driven := &model.Critic{Name: "c", Mode: model.ModeReview, EverySec: 600, Cache: "gh-cache"}
	if d := lateBy(driven, beat, now); d != 0 {
		t.Fatalf("a cache-driven critic shows %s late", d)
	}
}
