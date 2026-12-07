package orgapprove

import (
	"testing"

	"github.com/jack-work/ebac/plugins/github/internal/mergecheck"
	"github.com/jack-work/ebac/sdk/model"
)

// Synthetic identities (#147b: the real ones are the fleet's trusted config).
const (
	testRepo = "example-org/example-repo"
	testSelf = "user-o"
)

var (
	testRV = &model.Reviewers{Architect: []string{"architect-review", "arch-person"}, Approver: "arch-person", Agent: "agent-reviewer", Automaton: "automaton",
		Named: "named-reviewer", Lair: []string{"peer-a", "peer-b", "peer-c"}}
	testWho = ident{repo: testRepo, self: testSelf, bots: mergecheck.BotsOf(testRV)}
)

// #147b: org-approve takes its repo, the owner's login and the bots from the trusted config; any missing -> refused.
func TestOrgApproveWithoutTrustedIdentityRefuses(t *testing.T) {
	for name, p := range map[string]Pass{
		"no repo":      {Reviewers: testRV, Watch: model.OrgApproveWatch{Self: testSelf}},
		"no self":      {Reviewers: testRV, Watch: model.OrgApproveWatch{Repo: testRepo}},
		"no reviewers": {Watch: model.OrgApproveWatch{Repo: testRepo, Self: testSelf}},
	} {
		if _, err := identOf(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if w, err := identOf(Pass{Reviewers: testRV, Watch: model.OrgApproveWatch{Repo: testRepo, Self: testSelf}}); err != nil || w.self != testSelf || len(w.bots) != 3 {
		t.Fatalf("full set: %+v %v", w, err)
	}
}

// Review B1: the architect bot's own login is no automation reviewer here: its CHANGES_REQUESTED stays a human change
// request (the pre-#147b set was the approver, the agent and the automaton).
func TestTheArchitectBotLoginIsNotSkipped(t *testing.T) {
	w, err := identOf(Pass{Reviewers: testRV, Watch: model.OrgApproveWatch{Repo: testRepo, Self: testSelf}})
	if err != nil {
		t.Fatal(err)
	}
	if isBotLogin("architect-review", w) {
		t.Fatalf("the architect bot's own login was skipped as a bot")
	}
	for _, l := range []string{"arch-person", "agent-reviewer", "automaton", "AUTOMATON"} {
		if !isBotLogin(l, w) {
			t.Errorf("%s: not skipped", l)
		}
	}
	if isBotLogin("", w) {
		t.Fatalf("an empty login matched a bot")
	}
}
