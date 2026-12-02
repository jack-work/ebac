package forge

import (
	"bytes"
	"strings"
	"time"
)

// clock is the read timer's time source (a test seam: a fake gh answers at
// once, so a test that needs a slow reply moves this clock instead).
var clock = time.Now

// SlowReply is the reply time past which the next round's batch of that read
// is halved (#121): GHE cuts a GraphQL reply at about 10 s (measured
// 10.4-11.4 s, a 200 with a 15-byte body), so batches are sized to answer
// well inside it.
const SlowReply = 5 * time.Second

// ProbeBatch bounds how many PRs one probe asks (one point for a critic's
// whole set at the default).
const ProbeBatch = 50

// readKind is which read a reply was for: a full read (FetchPRs) and a probe
// (ProbePRs) are sized apart, so a slow probe shrinks the probe and a slow
// full read the full read (#121 review B1).
type readKind int

const (
	fullRead readKind = iota
	probeRead
)

// sizes are each read's cap and its growth step per round without a slow
// reply: back to the cap in about ten rounds.
var sizes = [...]struct{ cap, step int }{fullRead: {PRBatch, 1}, probeRead: {ProbeBatch, 5}}

// noteReply records how long one GraphQL call of a read took to answer.
func (g *GH) noteReply(k readKind, d time.Duration) {
	g.spendMu.Lock()
	g.slowest[k] = max(g.slowest[k], d)
	g.spendMu.Unlock()
}

// SetPRBatch sets how many PRs one full read asks (FetchPRs) and SetProbeBatch
// how many one probe asks (ProbePRs): the sizes a critic carried from its last
// round. n <= 0 or past the cap is the cap.
func (g *GH) SetPRBatch(n int)    { g.setBatch(fullRead, n) }
func (g *GH) SetProbeBatch(n int) { g.setBatch(probeRead, n) }

func (g *GH) setBatch(k readKind, n int) {
	g.spendMu.Lock()
	g.batchN[k] = n
	g.spendMu.Unlock()
}

func (g *GH) batchNow(k readKind) int {
	g.spendMu.Lock()
	n := g.batchN[k]
	g.spendMu.Unlock()
	if n <= 0 || n > sizes[k].cap {
		return sizes[k].cap
	}
	return n
}

func (g *GH) prBatchNow() int    { return g.batchNow(fullRead) }
func (g *GH) probeBatchNow() int { return g.batchNow(probeRead) }

// NextPRBatch and NextProbeBatch are the sizes the next round should read
// with: half this round's (at least 1) when a reply of that read took longer
// than SlowReply, else one step more, back up to the cap.
func (g *GH) NextPRBatch() int    { return g.nextBatch(fullRead) }
func (g *GH) NextProbeBatch() int { return g.nextBatch(probeRead) }

func (g *GH) nextBatch(k readKind) int {
	n := g.batchNow(k)
	g.spendMu.Lock()
	slow := g.slowest[k] > SlowReply
	g.spendMu.Unlock()
	if slow {
		return max(1, n/2)
	}
	return min(sizes[k].cap, n+sizes[k].step)
}

// Slowest is the longest GraphQL reply of either read this GH has had.
func (g *GH) Slowest() time.Duration {
	g.spendMu.Lock()
	defer g.spendMu.Unlock()
	return max(g.slowest[fullRead], g.slowest[probeRead])
}

// truncatedRun says whether a failed gh call failed reading a reply GitHub
// cut short ("unexpected EOF"), not because this process's own deadline
// ended it (run's "gh timed out after ...": GitHub hung, halves would hang too).
func truncatedRun(err error) bool {
	m := err.Error()
	return !strings.HasPrefix(m, "gh timed out") && strings.Contains(m, "unexpected EOF")
}

// cutJSON says whether a body gh printed with exit 0 is JSON that stops short
// (nothing, or what starts as a JSON object), not some other answer (a
// proxy's HTML page: splitting it would only spend more calls).
func cutJSON(out []byte) bool {
	b := bytes.TrimSpace(out)
	return len(b) == 0 || b[0] == '{'
}
