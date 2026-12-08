// Package ciconf holds the CI names ebac's merge checks read: the status-context
// pipelines whose failure is a red at a head, and the build queues of the
// deployment's work repository. Public ebac names none of them: the
// deployment's file (EnvFile) supplies them, the same way the disclose list is
// supplied. Unset, every list is empty: no pipeline is read and no queue is.
package ciconf

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
)

// EnvFile names the deployment's JSON file. Set but unreadable or invalid:
// the process does not start (fail closed). Unset: no names.
const EnvFile = "EBAC_CI_NAMES"

// Pipeline is one status-context prefix whose FAILURE or ERROR at the head is
// a red. A red is lifted by the board mark "red_not_ours", or by AltProof when
// set (a mark that proves only this pipeline's red is not ours).
type Pipeline struct {
	Name     string `json:"name"`
	AltProof string `json:"alt_proof,omitempty"`
}

// Names are the deployment's CI names.
type Names struct {
	Pipelines []Pipeline `json:"pipelines"`
	// QueuePrefix is the prefix shared by the work repository's build queues
	// ("" = none); short queue names drop it.
	QueuePrefix string `json:"queue_prefix"`
	// FastJobs are the queues read at a head as evidence; TestJobs are those
	// that run tests.
	FastJobs []string `json:"fast_jobs"`
	TestJobs []string `json:"test_jobs"`
	// LintJob is the fast queue whose non-PASS verdict is a red at a head and
	// whose job reports the crates it covered.
	LintJob string `json:"lint_job"`
}

var (
	mu  sync.RWMutex
	cur = mustLoad(load(os.Getenv, os.ReadFile))
)

// Get returns the deployment's names.
func Get() Names {
	mu.RLock()
	defer mu.RUnlock()
	return cur
}

// HasPrefix says whether queue belongs to the work repository (false when no
// prefix is configured).
func (n Names) HasPrefix(queue string) bool {
	return n.QueuePrefix != "" && strings.HasPrefix(queue, n.QueuePrefix)
}

// Short drops the work repository's prefix from a queue name.
func (n Names) Short(queue string) string {
	if n.QueuePrefix == "" {
		return queue
	}
	return strings.TrimPrefix(queue, n.QueuePrefix)
}

// IsFast and IsTest say whether queue is one of FastJobs / TestJobs.
func (n Names) IsFast(queue string) bool { return slices.Contains(n.FastJobs, queue) }
func (n Names) IsTest(queue string) bool { return slices.Contains(n.TestJobs, queue) }

// SetForTest replaces the names for a test and returns the restore func.
func SetForTest(n Names) func() {
	mu.Lock()
	old := cur
	cur = n
	mu.Unlock()
	return func() {
		mu.Lock()
		cur = old
		mu.Unlock()
	}
}

func load(getenv func(string) string, read func(string) ([]byte, error)) (Names, error) {
	p := getenv(EnvFile)
	if p == "" {
		return Names{}, nil
	}
	b, err := read(p)
	if err != nil {
		return Names{}, fmt.Errorf("%s=%s: %v", EnvFile, p, err)
	}
	var n Names
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&n); err != nil {
		return Names{}, fmt.Errorf("%s=%s: %v", EnvFile, p, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Names{}, fmt.Errorf("%s=%s: trailing data after the JSON object", EnvFile, p)
	}
	for _, pl := range n.Pipelines {
		if strings.TrimSpace(pl.Name) == "" {
			return Names{}, fmt.Errorf("%s=%s: a pipeline with no name", EnvFile, p)
		}
	}
	if n.LintJob != "" && !slices.Contains(n.FastJobs, n.LintJob) {
		return Names{}, fmt.Errorf("%s=%s: lint_job %q is not one of fast_jobs", EnvFile, p, n.LintJob)
	}
	for _, q := range n.TestJobs {
		if !slices.Contains(n.FastJobs, q) {
			return Names{}, fmt.Errorf("%s=%s: test job %q is not one of fast_jobs", EnvFile, p, q)
		}
	}
	return n, nil
}

func mustLoad(n Names, err error) Names {
	if err != nil {
		panic("ciconf: " + err.Error())
	}
	return n
}
