package github

import (
	"testing"
)

// #121: a review critic reads with the full-read and probe batches it carried
// (here 2 each: PRs 1-4 are two probes and two full queries), and a round with
// no reply slower than 5 s grows them back a step for the next round (full +1,
// probe +5). RED if read ignores Runtime.PRBatch or ProbeBatch (one query of 4)
// or never records the next sizes.
func TestAReviewCriticReadsWithItsCarriedBatchAndGrowsItBack(t *testing.T) {
	r := newProbeRig(t)
	r.w.Runtime.PRBatch, r.w.Runtime.ProbeBatch = 2, 2
	r.round(nil, t0, "CALL 1,2 probe", "CALL 3,4 probe", "CALL 1,2 full", "CALL 3,4 full")
	if r.w.Runtime.PRBatch != 3 || r.w.Runtime.ProbeBatch != 7 {
		t.Fatalf("next batches full %d probe %d, want 3 and 7", r.w.Runtime.PRBatch, r.w.Runtime.ProbeBatch)
	}
	r.w.Runtime.ProbeBatch = 0
	r.w.Runtime.PRBatch = 10
	r.w.Runtime.Probe, r.w.Runtime.EditsSince = nil, nil
	r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	if r.w.Runtime.PRBatch != 0 {
		t.Fatalf("next batch %d at the default, want 0 (omitted)", r.w.Runtime.PRBatch)
	}
}
