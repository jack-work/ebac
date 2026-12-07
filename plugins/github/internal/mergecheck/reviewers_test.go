package mergecheck

import (
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// testRV are synthetic review identities (#147b: the real ones are the fleet's trusted config).
var testRV = &model.Reviewers{Architect: []string{"architect-review", archPerson}, Approver: "arch-person", Agent: AgentReviewer, Automaton: Automaton,
	Named: "named-reviewer", Lair: []string{"peer-a", "peer-b", "peer-c"}}

const (
	archPerson    = "arch-person"
	AgentReviewer = "agent-reviewer"
	Automaton     = "automaton"
)

// #147b: the bot approvals counted are the trusted set's (In.Bots); an approval by a login outside it does not count.
func TestBotApprovalsComeFromTheTrustedSet(t *testing.T) {
	c := base()
	c.Facts.Reviews = []Review{rev(AgentReviewer, "APPROVED", head, tree)}
	if ok, _, _ := evBotApproval(c); !ok {
		t.Fatalf("the agent reviewer in the set: not counted")
	}
	c.Bots = []string{"someone-else"}
	if ok, _, _ := evBotApproval(c); ok {
		t.Fatalf("an approval by a login outside the trusted set counted")
	}
}

// Review B1: the architect BOT's own login is a verdict source, never an override. Its APPROVED review neither counts
// as a bot approval nor supersedes an architect REQUEST_CHANGES; the approver's does both (the pre-#147b behaviour).
func TestTheArchitectBotLoginIsNoOverride(t *testing.T) {
	c := base()
	c.Facts.Reviews = []Review{rev("architect-review", "APPROVED", head, tree)}
	if ok, _, _ := evBotApproval(c); ok {
		t.Fatalf("the architect bot's own APPROVED review counted as a bot approval")
	}
	rc := &Arch{Verdict: "REQUEST_CHANGES", Sha: head[:8], At: "2026-11-12T10:00:00Z"}
	f := &Facts{State: "OPEN", Oid: head, Reviews: []Review{{Login: "architect-review", State: "APPROVED", At: "2026-11-12T12:00:00Z"}}}
	if ArchBlock(f, rc, testRV.Approver) == "" {
		t.Fatalf("the architect bot's own APPROVED review superseded an architect RC")
	}
	f.Reviews[0].Login = archPerson
	if ArchBlock(f, rc, testRV.Approver) != "" {
		t.Fatalf("the approver's APPROVED review after the RC did not supersede it")
	}
}
