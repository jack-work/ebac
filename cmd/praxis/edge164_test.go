package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/praxis"
)

// #164 (August piece 1): the hand verbs (status, done, split) move an issue only along an edge
// of the transition table; an illegal edge is refused naming it, before any write. On master
// every refused row below was accepted (red), e.g. a done issue set back to split.

type edgeVerbCase struct {
	description string
	seed        map[string]any // issue 1300's praxis keys
	argv        string
	expected    string // "ok" or the exact error
	status      string // praxis.status after the verb ("" = unchanged seed)
}

func edgeSeed(status string, extra map[string]any) map[string]any {
	m := map[string]any{"topic": "Effort ledger live", "k": 0, "n": 2, "summary": "P", "delivers": "PD", "status": status}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// childArgs marks a split row: the harness appends two valid --child-file leaf specs.
const childArgs = "<two child files>"

var doneKids = []map[string]any{{"number": 5001, "k": 1, "summary": "a", "status": "done"}, {"number": 5002, "k": 2, "summary": "b", "status": "done"}}

// RED on master for every "praxis: bad_edge" row; RED with the edge check removed from setStatus
// (mutant M15) or from split (M16), or with a ruled edge dropped: in-progress -> pr-open (M4b),
// handoff -> in-progress (M5b), pr-open -> handoff (M6b).
func TestHandVerbsMoveOnlyAlongTheEdgeTable(t *testing.T) {
	cases := []edgeVerbCase{
		{"done -> split by hand is refused", edgeSeed("done", map[string]any{"children": doneKids}),
			"issue status 1300 split", "praxis: bad_edge: done -> split: done is terminal; no edge leaves it", ""},
		{"claimed -> pr-open by hand is refused", edgeSeed("claimed", nil),
			"issue status 1300 pr-open --pr 1500", "praxis: bad_edge: claimed -> pr-open: from claimed the legal next statuses are split, in-progress, resolved", ""},
		{"in-progress -> done skips the PR and is refused", edgeSeed("in-progress", nil),
			"issue done 1300 --pr 1500", "praxis: bad_edge: in-progress -> done: from in-progress the legal next statuses are handoff, pr-open, resolved", ""},
		{"resolved -> claimed is refused", edgeSeed("resolved", map[string]any{"reason": "obsolete"}),
			"issue status 1300 claimed", "praxis: bad_edge: resolved -> claimed: resolved is terminal; no edge leaves it", ""},
		{"claimed -> done by the done verb is refused", edgeSeed("claimed", nil),
			"issue done 1300 --pr 1500", "praxis: bad_edge: claimed -> done: from claimed the legal next statuses are split, in-progress, resolved", ""},
		{"an in-progress issue is not split; no child is created", edgeSeed("in-progress", nil),
			"issue split 1300 --live-change no " + childArgs, "praxis: bad_edge: in-progress -> split: from in-progress the legal next statuses are handoff, pr-open, resolved", ""},
		{"claimed -> in-progress", edgeSeed("claimed", nil), "issue status 1300 in-progress", "ok", "in-progress"},
		{"in-progress -> handoff", edgeSeed("in-progress", nil), "issue status 1300 handoff", "ok", "handoff"},
		{"in-progress -> pr-open by hand (until piece 4 sets it from the PR)", edgeSeed("in-progress", nil), "issue status 1300 pr-open --pr 1500", "ok", "pr-open"},
		{"handoff -> in-progress: the implementer bounced it", edgeSeed("handoff", nil), "issue status 1300 in-progress", "ok", "in-progress"},
		{"pr-open -> handoff: the PR closed unmerged", edgeSeed("pr-open", map[string]any{"prs": []int{1500}}), "issue status 1300 handoff", "ok", "handoff"},
		{"handoff -> claimed is refused", edgeSeed("handoff", nil),
			"issue status 1300 claimed", "praxis: bad_edge: handoff -> claimed: from handoff the legal next statuses are pr-open, in-progress, resolved", ""},
		{"handoff -> pr-open with its PR", edgeSeed("handoff", nil), "issue status 1300 pr-open --pr 1500", "ok", "pr-open"},
		{"pr-open -> done by the done verb", edgeSeed("pr-open", map[string]any{"prs": []int{1500}}), "issue done 1300", "ok", "done"},
		{"pr-open -> pr-open adds a PR (same status)", edgeSeed("pr-open", map[string]any{"prs": []int{1500}}), "issue status 1300 pr-open --pr 1501", "ok", "pr-open"},
		{"resolved by hand without a reason is refused by the validator", edgeSeed("claimed", nil),
			"issue status 1300 resolved", "praxis: bad_reason: resolved needs a reason: obsolete, superseded:#N, wont-do or problem", ""},
	}
	for _, tc := range cases {
		t.Run(tc.description, func(t *testing.T) {
			f := newFake()
			f.ensure(reg)
			f.answer = created(f)
			seedIssue(f, 1300, tc.seed)
			app, _ := testApp(f)
			args := strings.Fields(tc.argv)
			if strings.HasSuffix(tc.argv, childArgs) {
				// #157: a split takes each child as a JSON file with every leaf section
				args = append(strings.Fields(strings.TrimSuffix(tc.argv, childArgs)), childFiles(t, leafSpec("x", "does x", nil), leafSpec("y", "does y", nil))...)
			}
			err := app.Dispatch(context.Background(), args)
			got := "ok"
			if err != nil {
				got = err.Error()
			}
			if got != tc.expected {
				t.Fatalf("%s: err = %q, want %q", tc.description, got, tc.expected)
			}
			m := f.forms["@ebac-gh-cache-repo-issue-1300"]
			if tc.expected != "ok" {
				if len(f.sets) != 0 {
					t.Fatalf("%s: refused but wrote %v", tc.description, f.sets)
				}
				if m["praxis.status"] != tc.seed["status"] {
					t.Fatalf("%s: status = %v, want the seed's %v", tc.description, m["praxis.status"], tc.seed["status"])
				}
				return
			}
			if m["praxis.status"] != tc.status {
				t.Fatalf("%s: status = %v, want %s", tc.description, m["praxis.status"], tc.status)
			}
		})
	}
}

// Review r1 B1 (#164): adopt stores a resolved issue's reason, and adopting it back to an open status
// removes the stored reason, so neither form trips bad_reason. RED at d678e89 (praxisKeys had no
// reason); RED with the reason write dropped (M19) or the stale-reason delete dropped (M20); RED with
// the delete made unconditional (M21: deleting an absent key fails, as in figaro).
func TestAdoptResolvedKeepsItsReasonAndAdoptBackClearsIt(t *testing.T) {
	f := newFake()
	seedIssue(f, 1300, edgeSeed("claimed", nil))
	app, _ := testApp(f)
	ctx := context.Background()
	ref := "@ebac-gh-cache-repo-issue-1300"
	adopt := func(spec string) error {
		p := filepath.Join(t.TempDir(), "spec.json")
		if err := os.WriteFile(p, []byte(spec), 0o644); err != nil {
			t.Fatal(err)
		}
		return app.Dispatch(ctx, []string{"issue", "adopt", "1300", "--spec", p})
	}
	stored := func() praxis.Issue {
		is, err := praxis.FromForm(nested(f.forms[ref]))
		if err != nil {
			t.Fatal(err)
		}
		return is
	}
	if err := adopt(`{"topic":"Effort ledger live","k":0,"n":2,"summary":"P","delivers":"PD","status":"resolved","reason":"superseded:#9001"}`); err != nil {
		t.Fatalf("adopt resolved: %v", err)
	}
	if is := stored(); is.Status != praxis.Resolved || is.Reason != "superseded:#9001" {
		t.Fatalf("stored status %q reason %q, want resolved, superseded:#9001", is.Status, is.Reason)
	}
	if err := praxis.Validate(stored(), nil); err != nil {
		t.Fatalf("the stored resolved form does not validate: %v", err)
	}
	if err := adopt(`{"topic":"Effort ledger live","k":0,"n":2,"summary":"P","delivers":"PD","status":"claimed"}`); err != nil {
		t.Fatalf("adopt back to claimed: %v", err)
	}
	if _, ok := f.forms[ref]["praxis.reason"]; ok {
		t.Fatalf("praxis.reason = %v survived the adopt back to claimed", f.forms[ref]["praxis.reason"])
	}
	if err := praxis.Validate(stored(), nil); err != nil {
		t.Fatalf("the stored claimed form does not validate: %v", err)
	}
	if err := adopt(`{"topic":"Effort ledger live","k":0,"n":2,"summary":"P","delivers":"PD","status":"claimed"}`); err != nil {
		t.Fatalf("a second adopt with no reason stored: %v", err)
	}
}
