package forge

import "time"

// clock is the read timer's time source (a test seam: a fake gh answers at
// once, so a test that needs a slow reply moves this clock instead).
var clock = time.Now

// SlowReply is the reply time past which the next round's PR batch is
// halved (#121): GHE cuts a GraphQL reply at about 10 s (measured 10.4-11.4 s,
// a 200 with a 15-byte body), so batches are sized to answer well inside it.
const SlowReply = 5 * time.Second

// noteReply records how long one GraphQL call took to answer.
func (g *GH) noteReply(d time.Duration) {
	g.spendMu.Lock()
	g.slowest = max(g.slowest, d)
	g.spendMu.Unlock()
}

// SetPRBatch sets how many PRs one full read asks (FetchPRs): the size a
// critic carried from its last round. n <= 0 or past PRBatch is PRBatch.
func (g *GH) SetPRBatch(n int) {
	g.spendMu.Lock()
	g.prBatch = n
	g.spendMu.Unlock()
}

// prBatchNow is the PR batch this round reads with.
func (g *GH) prBatchNow() int {
	g.spendMu.Lock()
	n := g.prBatch
	g.spendMu.Unlock()
	if n <= 0 || n > PRBatch {
		return PRBatch
	}
	return n
}

// NextPRBatch is the batch size the next round should read with: half this
// round's (at least 1) when a reply this round took longer than SlowReply,
// else one more, back up to PRBatch (grow back slowly: one PR a round).
func (g *GH) NextPRBatch() int {
	n := g.prBatchNow()
	g.spendMu.Lock()
	slow := g.slowest > SlowReply
	g.spendMu.Unlock()
	if slow {
		return max(1, n/2)
	}
	return min(PRBatch, n+1)
}

// Slowest is the longest GraphQL reply this GH has had.
func (g *GH) Slowest() time.Duration {
	g.spendMu.Lock()
	defer g.spendMu.Unlock()
	return g.slowest
}
