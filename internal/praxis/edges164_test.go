package praxis

import (
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// #164 (August piece 1): the transition table, the resolved and handoff states, and their
// validator rules.

// test-data: testdata/edges.json
//
//go:embed testdata/edges.json
var edgesJSON []byte

type edgeCase struct {
	Description string `json:"description"`
	From        Status `json:"from"`
	To          Status `json:"to"`
	Expected    string `json:"expected"` // "ok" or the exact error
}

// Every (from, to) over foreign + each status, plus adversarial spellings, from the case file.
// RED if a row of the edge table gains or loses a status (mutants M1-M7), if the same-status
// rewrite is refused (M8), or if an unknown status is accepted (M9, M10). Back edges: M4, M5, M6 (+b rows in cmd).
func TestEdgeTable(t *testing.T) {
	var f struct{ Cases []edgeCase }
	if err := json.Unmarshal(edgesJSON, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Cases) != 64 {
		t.Fatalf("edges.json has %d cases, want 64 (8 from-states x 7 statuses + 8 adversarial)", len(f.Cases))
	}
	for _, c := range f.Cases {
		err := ValidateEdge(c.From, c.To)
		got := "ok"
		if err != nil {
			got = err.Error()
		}
		if got != c.Expected {
			t.Errorf("%s: ValidateEdge(%q, %q) = %q, want %q", c.Description, c.From, c.To, got, c.Expected)
		}
	}
}

// The case file covers every pair exactly once, and the status set is the seven the design names,
// so a new status cannot ship without its rows. RED if a status is added or dropped (M17).
func TestEdgeCasesCoverEveryPair(t *testing.T) {
	want := []Status{"claimed", "split", "in-progress", "handoff", "pr-open", "done", "resolved"}
	if len(Statuses) != len(want) {
		t.Fatalf("Statuses = %v, want %v", Statuses, want)
	}
	for k := range want {
		if Statuses[k] != want[k] {
			t.Fatalf("Statuses = %v, want %v", Statuses, want)
		}
	}
	var f struct{ Cases []edgeCase }
	if err := json.Unmarshal(edgesJSON, &f); err != nil {
		t.Fatal(err)
	}
	seen := map[[2]Status]int{}
	for _, c := range f.Cases {
		seen[[2]Status{c.From, c.To}]++
	}
	for _, from := range append([]Status{""}, want...) {
		for _, to := range want {
			if n := seen[[2]Status{from, to}]; n != 1 {
				t.Errorf("pair %q -> %q has %d cases, want 1", from, to, n)
			}
		}
	}
}

// A refused edge is the typed refusal the sync turns into an alarm key.
func TestBadEdgeIsATypedRefusalWithItsAlarmKey(t *testing.T) {
	var r *Refusal
	if err := ValidateEdge(Done, Split); !errors.As(err, &r) || r.Rule != RuleBadEdge {
		t.Fatalf("err = %v, want a bad_edge refusal", err)
	}
	if r.AlarmKey() != "sync.alarm.praxis.bad_edge" {
		t.Fatalf("alarm key = %q", r.AlarmKey())
	}
}

// Validator rows for the new states. RED: M11 (reason check gone), M12 (superseded pattern loosened),
// M13 (done counts only done children), M14 (a reason allowed on any status).
func TestValidateResolvedAndHandoff(t *testing.T) {
	c := childIssue()
	mut := func(f func(*Issue)) Issue { i := c; f(&i); return i }
	pdone := func(st ...Status) Issue {
		p := parentIssue()
		p.Status, p.PRs, p.N, p.Children = Done, nil, len(st), nil
		for k, s := range st {
			p.Children = append(p.Children, Child{Number: 1001 + k, K: k + 1, Summary: "x", Status: s})
		}
		return p
	}
	cases := []struct {
		description string
		issue       Issue
		expected    string
	}{
		{"handoff is a status", mut(func(i *Issue) { i.Status = Handoff }), "ok"},
		{"resolved obsolete", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "obsolete" }), "ok"},
		{"resolved wont-do", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "wont-do" }), "ok"},
		{"resolved problem", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "problem" }), "ok"},
		{"resolved superseded by #12", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "superseded:#12" }), "ok"},
		{"resolved with no reason", mut(func(i *Issue) { i.Status = Resolved }),
			"praxis: bad_reason: resolved needs a reason: obsolete, superseded:#N, wont-do or problem"},
		{"resolved superseded with no number", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "superseded:#" }),
			`praxis: bad_reason: reason "superseded:#" is not obsolete, superseded:#N, wont-do or problem`},
		{"resolved superseded without the #", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "superseded:12" }),
			`praxis: bad_reason: reason "superseded:12" is not obsolete, superseded:#N, wont-do or problem`},
		{"resolved superseded by #0", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "superseded:#0" }),
			`praxis: bad_reason: reason "superseded:#0" is not obsolete, superseded:#N, wont-do or problem`},
		{"resolved superseded with a trailing line", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "superseded:#12\nx" }),
			`praxis: bad_reason: reason "superseded:#12\nx" is not obsolete, superseded:#N, wont-do or problem`},
		{"resolved upper-case reason", mut(func(i *Issue) { i.Status, i.Reason = Resolved, "Obsolete" }),
			`praxis: bad_reason: reason "Obsolete" is not obsolete, superseded:#N, wont-do or problem`},
		{"resolved whitespace reason", mut(func(i *Issue) { i.Status, i.Reason = Resolved, " " }),
			`praxis: bad_reason: reason " " is not obsolete, superseded:#N, wont-do or problem`},
		{"a reason on an open issue", mut(func(i *Issue) { i.Status, i.Reason = InProgress, "obsolete" }),
			`praxis: bad_reason: status in-progress carries reason "obsolete"; only resolved has a reason`},
		{"split issue done: every child done", pdone(Done, Done), "ok"},
		{"split issue done: every child resolved", pdone(Resolved, Resolved), "ok"},
		{"split issue done: children done and resolved", pdone(Done, Resolved), "ok"},
		{"split issue done: one child still open", pdone(Done, Resolved, PROpen),
			"praxis: done_without_prs: done needs its PRs, or (for a split issue) every child done or resolved"},
	}
	for _, tc := range cases {
		err := Validate(tc.issue, openParent)
		got := "ok"
		if err != nil {
			got = err.Error()
		}
		if got != tc.expected {
			t.Errorf("%s: Validate = %q, want %q", tc.description, got, tc.expected)
		}
	}
}

// test-data: testdata/live-shape-split-parent.json
//
//go:embed testdata/live-shape-split-parent.json
var liveSplitParent []byte

// liveSplitParentRecord: the private verbatim record when EBAC_LIVE_FIXTURES names a directory
// holding praxis-split-parent.json (the fleet's flake check), else the embedded shape copy.
func liveSplitParentRecord(t *testing.T) ([]byte, string) {
	t.Helper()
	dir := os.Getenv("EBAC_LIVE_FIXTURES")
	if dir == "" {
		return liveSplitParent, "embedded shape copy"
	}
	b, err := os.ReadFile(filepath.Join(dir, "praxis-split-parent.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b, dir
}

// A live split parent (the public copy is shape-verbatim: a private repo's issue 0 of 4 claimed
// pieces, text scrubbed to same-length x, numbers synthetic; the fleet runs this test over the
// verbatim record): it validates, it may only go to done or resolved, and it is not done while a
// piece is open. RED: M3 (split row).
func TestLiveShapeSplitParentEdges(t *testing.T) {
	record, source := liveSplitParentRecord(t)
	t.Logf("records: %s", source)
	var form map[string]any
	if err := json.Unmarshal(record, &form); err != nil {
		t.Fatal(err)
	}
	is, err := FromForm(form)
	if err != nil {
		t.Fatal(err)
	}
	open := 0
	for _, c := range is.Children {
		if !c.Status.Terminal() {
			open++
		}
	}
	if is.Status != Split || len(is.Children) != 4 || open == 0 {
		t.Fatalf("record: status %q, %d children, %d open; want split, 4, at least 1 open", is.Status, len(is.Children), open)
	}
	if err := Validate(is, nil); err != nil {
		t.Fatalf("the live parent does not validate: %v", err)
	}
	for _, tc := range []struct {
		to   Status
		want string
	}{
		{Done, "ok"},
		{Resolved, "ok"},
		{InProgress, "praxis: bad_edge: split -> in-progress: from split the legal next statuses are done, resolved"},
		{Claimed, "praxis: bad_edge: split -> claimed: from split the legal next statuses are done, resolved"},
	} {
		got := "ok"
		if err := ValidateEdge(is.Status, tc.to); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("split -> %s = %q, want %q", tc.to, got, tc.want)
		}
	}
	is.Status = Done
	if err := Validate(is, nil); err == nil || err.Error() != "praxis: done_without_prs: done needs its PRs, or (for a split issue) every child done or resolved" {
		t.Fatalf("done with 4 claimed pieces: %v", err)
	}
}

// Review r1 WN1 (#164): a resolved parent takes no new child, as a done one does not. RED at d678e89
// (only done was checked); RED with the terminal check narrowed back to done (M22).
func TestAChildOfAResolvedParentIsRefused(t *testing.T) {
	for _, tc := range []struct {
		parent Status
		want   string
	}{
		{Resolved, "praxis: parent_done: parent #1000 is resolved"},
		{Done, "praxis: parent_done: parent #1000 is done"},
		{Split, "ok"},
	} {
		got := "ok"
		if err := Validate(childIssue(), &ParentState{Number: 1000, Open: true, Status: tc.parent}); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("parent %s: Validate = %q, want %q", tc.parent, got, tc.want)
		}
	}
}
