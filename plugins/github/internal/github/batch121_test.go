package github

import (
	"testing"
)

// #121: a review critic reads with the full-read batch it carried (here 2:
// PRs 1-4 are two full queries), and a round with no reply slower than 5 s
// grows it back by one for the next round. RED if read ignores
// Runtime.PRBatch (one query of 4) or never records the next size.
func TestAReviewCriticReadsWithItsCarriedBatchAndGrowsItBack(t *testing.T) {
	r := newProbeRig(t)
	r.w.Runtime.PRBatch = 2
	r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2 full", "CALL 3,4 full")
	if r.w.Runtime.PRBatch != 3 {
		t.Fatalf("next batch %d, want 3", r.w.Runtime.PRBatch)
	}
	r.w.Runtime.PRBatch = 10
	r.w.Runtime.Probe, r.w.Runtime.EditsSince = nil, nil
	r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	if r.w.Runtime.PRBatch != 0 {
		t.Fatalf("next batch %d at the default, want 0 (omitted)", r.w.Runtime.PRBatch)
	}
}
