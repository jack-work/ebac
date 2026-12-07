package github

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// #108: a 77-PR critic holding 50 ended PRs whose updated_at a form never
// kept (""). Before the fix only the 50-PR recent window ever dropped one, so
// all 50 stayed forever. An ended PR with no recorded time was read closed in
// an earlier round: it is past the grace. Open PRs stay.
func TestEndedPRsWithNoRecordedTimeAreDropped(t *testing.T) {
	now := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	var prs []*model.PRState
	for n := 1; n <= 77; n++ {
		state := "OPEN"
		if n > 27 {
			state = []string{"MERGED", "CLOSED"}[n%2]
		}
		p := prState("example-org", "example-repo", n, state, now)
		p.UpdatedAt = ""
		prs = append(prs, p)
	}
	w, snap := critic(prs...)
	got := pruneClosed(w, snap, now)
	if len(got) != 50 || len(w.PRs) != 27 || len(snap.PRs) != 27 {
		t.Fatalf("dropped %d (want 50); critic keeps %d PRs, snapshot %d (want 27 each)", len(got), len(w.PRs), len(snap.PRs))
	}
	for _, ref := range w.PRs {
		if ref.Number > 27 {
			t.Fatalf("an ended PR stayed: %v", ref)
		}
	}
	// Control: an ended PR with a recorded time inside the grace stays.
	w, snap = critic(prState("example-org", "example-repo", 1, "OPEN", now), prState("example-org", "example-repo", 2, "MERGED", now.Add(-time.Hour)))
	if got := pruneClosed(w, snap, now); len(got) != 0 {
		t.Fatalf("a merge inside the grace was dropped: %s", strings.Join(got, ","))
	}
}
