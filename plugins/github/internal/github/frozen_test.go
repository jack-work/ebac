package github

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// #97: a critic whose rounds fail is frozen (replies to threads opened since its last good read are refused,
// and nobody was told). The second failure in a row wakes the seat once; the first and the third do not.
func TestAFrozenSnapshotWakesOnceAtTheSecondFailure(t *testing.T) {
	w := &model.Critic{Name: "lf"}
	w.Runtime.LastSuccess = time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	w.Runtime.LastError = "all 9 PR fetches failed: something went wrong"
	for n, want := range map[int]bool{1: false, 2: true, 3: false, 10: false} {
		w.Runtime.ConsecutiveFailures = n
		got := frozenWake(w, "lf")
		if (got != "") != want {
			t.Fatalf("failure %d: wake %q, want %v", n, got, want)
		}
		if want && (!strings.Contains(got, "2026-01-02T03:04:00Z") || !strings.Contains(got, "something went wrong")) {
			t.Fatalf("wake names no frozen time or cause: %q", got)
		}
	}
}
