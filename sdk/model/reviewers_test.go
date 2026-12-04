package model

import (
	"slices"
	"testing"
)

// Review B2: a blank entry is no identity: Missing names it, and an empty login (a deleted account's null author)
// matches nothing.
func TestBlankReviewerEntriesAreMissingAndMatchNothing(t *testing.T) {
	full := Reviewers{Architect: []string{"bot-a", "person-a"}, Approver: "person-a", Agent: "agent", Automaton: "auto", Named: "named", Lair: []string{"p1"}}
	if m := full.Missing(); len(m) != 0 {
		t.Fatalf("full set: missing %v", m)
	}
	for name, mut := range map[string]func(r *Reviewers){
		"architect blank":     func(r *Reviewers) { r.Architect = []string{""} },
		"architect one blank": func(r *Reviewers) { r.Architect = []string{"bot-a", ""} },
		"approver":            func(r *Reviewers) { r.Approver = "" },
		"lair blank":          func(r *Reviewers) { r.Lair = []string{""} },
	} {
		r := full
		r.Architect, r.Lair = slices.Clone(full.Architect), slices.Clone(full.Lair)
		mut(&r)
		if len(r.Missing()) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	blank := Reviewers{Architect: []string{""}}
	if blank.IsArchitect("") || SameLogin("", "") || SameLogin("x", "") || SameLogin("", "x") {
		t.Fatalf("an empty login matched")
	}
	if !full.IsArchitect("BOT-A") || !SameLogin("Person-A", "person-a") {
		t.Fatalf("case-insensitive match failed")
	}
}

// Review N2: the trust boundary. Apply sets every #147b identity from the TRUSTED authority, overwriting the form's
// value and reporting it as ignored; AuthorityOf reads them back.
func TestApplySetsTheTrustedIdentities(t *testing.T) {
	rv := &Reviewers{Architect: []string{"bot-a"}, Approver: "person-a", Agent: "agent", Automaton: "auto", Named: "named", Lair: []string{"p1"}}
	a := Authority{Source: SourceApprove, ApproveRepo: "trusted-org/repo", Reviewers: rv}
	w := &Critic{Source: SourceApprove, Requests: &ApproveWatch{Repo: "form-org/repo"}, Reviewers: &Reviewers{Agent: "evil"}}
	ign := a.Apply(w)
	if w.Requests.Repo != "trusted-org/repo" || w.Reviewers == nil || w.Reviewers.Agent != "agent" ||
		!slices.Contains(ign, "approve_requests.repo") || !slices.Contains(ign, "reviewers") {
		t.Fatalf("approve: repo %q reviewers %+v ignored %v", w.Requests.Repo, w.Reviewers, ign)
	}
	if got := AuthorityOf(w); got.ApproveRepo != "trusted-org/repo" || got.Reviewers == nil || got.Reviewers.Approver != "person-a" {
		t.Fatalf("AuthorityOf: %+v", got)
	}
	oa := Authority{Source: SourceOrgApprove, ApproveRepo: "trusted-org/repo", Self: "owner"}
	ow := &Critic{Source: SourceOrgApprove, OrgApprove: &OrgApproveWatch{Repo: "form-org/repo", Self: "mallory"}}
	ign = oa.Apply(ow)
	if ow.OrgApprove.Repo != "trusted-org/repo" || ow.OrgApprove.Self != "owner" || ow.GHWrite != nil ||
		!slices.Contains(ign, "org_approve.repo") || !slices.Contains(ign, "org_approve.self") {
		t.Fatalf("org-approve: %+v gh_write %v ignored %v", ow.OrgApprove, ow.GHWrite, ign)
	}
	if got := AuthorityOf(ow); got.Self != "owner" || got.ApproveRepo != "trusted-org/repo" || got.OursLogin != "" {
		t.Fatalf("org-approve AuthorityOf: %+v (Self must not become OursLogin: that makes a gh_write)", got)
	}
}
