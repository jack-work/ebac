package ghcache

import (
	"context"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// testRV are synthetic review identities (#147b: the real ones are the fleet's trusted config); the fixtures use them.
var testRV = &model.Reviewers{Architect: []string{"architect-review", "arch-person"}, Approver: "arch-person", Agent: "agent-reviewer", Automaton: "automaton",
	Named: "named-reviewer", Lair: []string{"peer-a", "peer-b", "peer-c"}}

// #147b: the reviewers are read from the critic's trusted model.Reviewers, never from literals in public code. The same
// deep read parsed under a different identity set credits nobody; under the fixture's set, every role.
func TestReviewersComeFromTheTrustedConfig(t *testing.T) {
	prs := fixturePRs(t)
	other := &model.Reviewers{Architect: []string{"nobody-a"}, Approver: "nobody-f", Agent: "nobody-b", Automaton: "nobody-c", Named: "nobody-d", Lair: []string{"nobody-e"}}
	var with Bots
	for _, pr := range prs {
		b, o := Parse(pr, testRV).Bots, Parse(pr, other).Bots
		if b.Agent != nil {
			with.Agent = b.Agent
		}
		if b.Named != nil {
			with.Named = b.Named
		}
		if b.Automaton != nil {
			with.Automaton = b.Automaton
		}
		with.Architect = append(with.Architect, b.Architect...)
		for k, v := range b.Lair {
			if with.Lair == nil {
				with.Lair = map[string]Lair{}
			}
			with.Lair[k] = v
		}
		if o.Agent != nil || o.Named != nil || o.Automaton != nil || len(o.Lair) > 0 {
			t.Fatalf("an identity set that names nobody in the fixture credited someone: %+v", o)
		}
		for _, a := range o.Architect {
			if a.Via == "review" {
				t.Fatalf("an architect review credited to a login outside the set: %+v", a)
			}
		}
	}
	if with.Agent == nil || with.Named == nil || with.Automaton == nil || len(with.Lair) == 0 || len(with.Architect) == 0 {
		t.Fatalf("the fixture's identity set must credit every role: %+v", with)
	}
}

// #147b: a round without the trusted reviewers refuses (named), before any GitHub call.
func TestARoundWithoutReviewersRefuses(t *testing.T) {
	_, err := Run(context.Background(), nil, State{}, Pass{})
	if err == nil || !strings.Contains(err.Error(), "reviewers") {
		t.Fatalf("no reviewers: err %v, want a refusal naming reviewers", err)
	}
}
