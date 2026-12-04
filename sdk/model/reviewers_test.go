package model

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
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

// #173 replay: the live effort-github critic and its trusted authority (testdata/shape-*: the live records' every key
// and value type, with ids, logins, hosts, repos, paths, regexes and timestamps replaced by synthetic values of the
// same shape). The VERBATIM records live on the private side: the fleet runs this same test over them by setting
// EBAC_LIVE_FIXTURES to a directory holding effort-github-critic.json and effort-github-trusted.json.
//
//go:embed testdata/shape-effort-github-critic.json
var shapeEffortGithubCritic []byte

//go:embed testdata/shape-effort-github-trusted.json
var shapeEffortGithubTrusted []byte

// A form saved before #147b carries no reviewers at all, and the trusted config supplies them (the live form at
// 21:08Z on 12-04, before ebacd re-saved it: the record with its reviewers key removed). That is no form value, so it
// is not "ignored": ebac ls said "form config ignored: reviewers" for a correct critic. The form as recorded (equal
// to trusted) is not named either; a value that differs still is (the rejecting witness). Either way the critic runs
// with the trusted identities.
func TestApplyNilFormReviewersIsNotIgnored(t *testing.T) {
	critic, trusted, source := shapeEffortGithubCritic, shapeEffortGithubTrusted, "embedded shape copy"
	if dir := os.Getenv("EBAC_LIVE_FIXTURES"); dir != "" {
		var err error
		if critic, err = os.ReadFile(filepath.Join(dir, "effort-github-critic.json")); err != nil {
			t.Fatal(err)
		}
		if trusted, err = os.ReadFile(filepath.Join(dir, "effort-github-trusted.json")); err != nil {
			t.Fatal(err)
		}
		source = dir
	}
	t.Logf("records: %s", source)
	var a Authority
	if err := json.Unmarshal(trusted, &a); err != nil || a.Reviewers == nil || len(a.Reviewers.Missing()) != 0 {
		t.Fatalf("trusted record: %v, reviewers %+v: not the incident's shape", err, a.Reviewers)
	}
	for _, c := range []struct {
		name    string
		edit    func(m map[string]any)
		flagged bool
	}{
		{"nil (the incident: a pre-#147b form)", func(m map[string]any) { delete(m, "reviewers") }, false},
		{"as recorded (equal to trusted)", func(map[string]any) {}, false},
		{"differs", func(m map[string]any) { m["reviewers"].(map[string]any)["agent"] = "mallory" }, true},
	} {
		var m map[string]any
		if err := json.Unmarshal(critic, &m); err != nil {
			t.Fatal(err)
		}
		if m["source"] != SourceScout || m["reviewers"] == nil {
			t.Fatalf("critic record: source %v reviewers %v: not the incident's shape", m["source"], m["reviewers"])
		}
		c.edit(m)
		var w Critic
		if err := json.Unmarshal(MustJSON(m), &w); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		ign := a.Apply(&w)
		if got := slices.Contains(ign, "reviewers"); got != c.flagged {
			t.Errorf("%s: reviewers flagged %v, want %v (ignored %v)", c.name, got, c.flagged, ign)
		}
		if w.Reviewers == nil || string(MustJSON(w.Reviewers)) != string(MustJSON(a.Reviewers)) {
			t.Errorf("%s: runs with %+v, want the trusted identities %+v", c.name, w.Reviewers, a.Reviewers)
		}
	}
}
