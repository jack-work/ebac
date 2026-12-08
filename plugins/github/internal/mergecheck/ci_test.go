package mergecheck

import (
	"testing"

	"github.com/jack-work/ebac/sdk/ciconf"
)

// The tests' CI names (the deployment supplies the real ones: sdk/ciconf).
const (
	testRuntime = "Runtime PR Pipeline"
	testRust    = "Rust PR Pipeline"
)

var testCI = ciconf.Names{
	Pipelines:   []ciconf.Pipeline{{Name: testRuntime}, {Name: testRust, AltProof: "rust_not_ours"}},
	QueuePrefix: "work.",
	FastJobs:    []string{"work.check-ni", "work.gate-kit", "work.gate-ext", "work.gate-services", "work.clippy-pr"},
	TestJobs:    []string{"work.gate-kit", "work.gate-ext", "work.gate-services"},
	LintJob:     "work.check-ni",
}

func init() { ciconf.SetForTest(testCI) }

// Without the deployment's names nothing is read as a red: the pipelines and the
// lint job are configuration, not code. With them, the same head is red. RED if
// a pipeline or queue name is hard-coded again.
func TestNoRedReadsOnlyTheDeploymentsNames(t *testing.T) {
	c := base()
	c.Facts.Contexts = []Context{{Name: testRuntime, State: "FAILURE"}}
	c.Jobs = []Job{{ID: 7, Queue: "work.check-ni", Verdict: "FAIL"}}
	if ok, _, why := evNoRed(c); ok {
		t.Fatalf("with the names: want a red, got ok (%s)", why)
	}
	restore := ciconf.SetForTest(ciconf.Names{})
	defer restore()
	if ok, _, why := evNoRed(c); !ok {
		t.Fatalf("no names: want no red, got %s", why)
	}
}
