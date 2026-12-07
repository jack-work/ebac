package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/praxis"
)

// #71hh (12-01): praxis issue split left the parent's n at 1 while its
// children carried k up to 3 (four live issues): the
// parent's form did not validate, so the sync alarmed unparseable.praxis.

func TestSplitIntoThreeSetsTheParentsNToThreeWithTheChildren(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	f.answer = created(f)
	seedIssue(f, 1476, map[string]any{"topic": "Effort ledger live", "k": 0, "n": 1, "summary": "P", "delivers": "PD", "status": "claimed"})
	app, _ := testApp(f)
	err := app.Dispatch(context.Background(), append([]string{"issue", "split", "1476", "--live-change", "no"},
		childFiles(t, leafSpec("first", "does one", nil), leafSpec("second", "does two", nil), leafSpec("third", "does three", nil))...))
	if err != nil {
		t.Fatal(err)
	}
	ref := "@ebac-gh-cache-repo-issue-1476"
	p := f.forms[ref]
	if p["praxis.n"] != float64(3) {
		t.Fatalf("parent n = %v, want 3", p["praxis.n"])
	}
	// issue-trees: n is written once, with the pending children, before the first child is asked for; the
	// split status after the last
	var nAt, childrenAt, statusAt, firstRegister, lastRegister = -1, -1, -1, -1, -1
	for i, s := range f.sets {
		switch {
		case s == ref+" praxis.n":
			if nAt != -1 {
				t.Fatalf("parent n written twice: sets %v", f.sets)
			}
			nAt = i
		case s == ref+" praxis.children" && childrenAt == -1:
			childrenAt = i
		case s == ref+" praxis.status":
			statusAt = i
		case strings.HasPrefix(s, reg+" "):
			if firstRegister == -1 {
				firstRegister = i
			}
			lastRegister = i
		}
	}
	if nAt > firstRegister || childrenAt > firstRegister || statusAt < lastRegister {
		t.Fatalf("parent n (set %d) and children (set %d) must precede the first ask (set %d), status (set %d) follow the last (set %d): %v",
			nAt, childrenAt, firstRegister, statusAt, lastRegister, f.sets)
	}
	is, err := praxis.FromForm(nested(p))
	if err != nil {
		t.Fatal(err)
	}
	if err := praxis.Validate(is, nil); err != nil {
		t.Fatalf("the split parent does not validate: %v", err)
	}
	if got := praxis.Title(is); got != "[Effort ledger live][0-3] P" {
		t.Fatalf("parent title = %q", got)
	}
}

func TestNewChildWithKOverItsParentsNIsRefusedAndWritesNothing(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	f.answer = created(f)
	seedIssue(f, 1476, map[string]any{"topic": "Effort ledger live", "k": 0, "n": 3, "summary": "P", "delivers": "PD", "status": "split",
		"children": []map[string]any{{"number": 5001, "k": 1, "summary": "a", "status": "claimed"}}})
	app, _ := testApp(f)
	err := app.Dispatch(context.Background(), strings.Fields(
		"issue new --topic Effort --k 4 --n 4 --parent 1476 --summary S --delivers D --live-change no"))
	var r *praxis.Refusal
	if !errors.As(err, &r) || r.Rule != praxis.RuleKOverParentN {
		t.Fatalf("err = %v, want a k_over_parent_n refusal", err)
	}
	if len(f.sets) != 0 {
		t.Fatalf("sets = %v, want none", f.sets)
	}
}

// Review B2: a parent that already has children is not split again (n
// would no longer count them all); nothing is created or written.
func TestSplitOfAParentWithChildrenIsRefusedBeforeAnyWrite(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	f.answer = created(f)
	seedIssue(f, 1476, map[string]any{"topic": "Effort ledger live", "k": 0, "n": 3, "summary": "P", "delivers": "PD", "status": "split",
		"children": []map[string]any{{"number": 5001, "k": 1, "summary": "a", "status": "claimed"},
			{"number": 5002, "k": 2, "summary": "b", "status": "claimed"}, {"number": 5003, "k": 3, "summary": "c", "status": "claimed"}}})
	app, _ := testApp(f)
	err := app.Dispatch(context.Background(), append([]string{"issue", "split", "1476", "--live-change", "no"},
		childFiles(t, leafSpec("x", "does x", nil), leafSpec("y", "does y", nil))...))
	if err == nil || err.Error() != "parent #1476 already has 3 children: split once, add a piece with praxis issue new" {
		t.Fatalf("err = %v", err)
	}
	if len(f.sets) != 0 {
		t.Fatalf("sets = %v, want none", f.sets)
	}
}

// Review r2 B2: a piece (k >= 1) is not split: its n is its parent's stack
// size. Refused before any child is created.
func TestSplitOfAPieceIsRefusedBeforeAnyCreate(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	f.answer = created(f)
	seedIssue(f, 1476, map[string]any{"topic": "Effort ledger live", "k": 0, "n": 3, "summary": "P", "delivers": "PD", "status": "split"})
	seedIssue(f, 5002, map[string]any{"topic": "Effort ledger live", "k": 2, "n": 3, "parent": 1476, "summary": "b", "delivers": "B", "status": "claimed"})
	app, _ := testApp(f)
	err := app.Dispatch(context.Background(), append([]string{"issue", "split", "5002", "--live-change", "no"},
		childFiles(t, leafSpec("x", "does x", nil), leafSpec("y", "does y", nil))...))
	if err == nil || err.Error() != "#5002 is piece 2 of 3: only an issue 0 splits; add a piece under it with praxis issue new" {
		t.Fatalf("err = %v", err)
	}
	if len(f.sets) != 0 {
		t.Fatalf("sets = %v, want none", f.sets)
	}
}
