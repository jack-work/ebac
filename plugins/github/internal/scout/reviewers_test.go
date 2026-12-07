package scout

import (
	"context"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// testRV are synthetic review identities (#147b: the real ones are the fleet's trusted config); the fixtures use them.
var testRV = &model.Reviewers{Architect: []string{"architect-review", "arch-person"}, Approver: "arch-person", Agent: "agent-reviewer", Automaton: "automaton",
	Named: "named-reviewer", Lair: []string{"peer-a", "peer-b", "peer-c"}}

// #147b: a scout round without the trusted reviewers refuses (named).
func TestAScoutRoundWithoutReviewersRefuses(t *testing.T) {
	if _, err := Run(context.Background(), nil, nil, State{}, Pass{}); err == nil || !strings.Contains(err.Error(), "reviewers") {
		t.Fatalf("no reviewers: err %v, want a refusal naming reviewers", err)
	}
}
