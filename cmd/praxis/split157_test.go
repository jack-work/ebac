package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/praxis"
)

// #157: a child is created with every leaf section, so split takes one JSON file per child, and every
// issue carries its path so its title reads from the root.

// leafSpec is one child's JSON spec with every leaf section; extra keys override (nil deletes).
func leafSpec(summary, delivers string, extra map[string]any) map[string]any {
	m := map[string]any{
		"summary": summary, "delivers": delivers,
		"why": "W", "approach": "A", "files": []string{"f.go: F"}, "needs": []string{"none"},
		"verify": []string{"go test ./..."}, "mutation": "drop the guard; the test fails; revert",
		"must_not_break": []string{"golden g"}, "size": "about 10 lines", "risks": []string{"R"},
	}
	for k, v := range extra {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return m
}

// childFiles writes each spec to a file and returns the --child-file arguments.
func childFiles(t *testing.T, specs ...map[string]any) []string {
	t.Helper()
	dir := t.TempDir()
	var args []string
	for i, s := range specs {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "child"+string(rune('a'+i))+".json")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--child-file", p)
	}
	return args
}

// leafFlags are the 'issue new' flags of every leaf section.
func leafFlags() []string {
	return []string{"--why", "W", "--approach", "A", "--file", "f.go: F", "--needs", "none", "--verify", "go test ./...",
		"--mutation", "drop the guard; the test fails; revert", "--must-not-break", "golden g", "--size", "about 10 lines", "--risk", "R"}
}

func TestSplitChildrenCarryTheirSections(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	var reqs []map[string]any
	f.answer = func(id string, req map[string]any) map[string]any {
		reqs = append(reqs, req)
		return created(f)(id, req)
	}
	seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "P", "delivers": "PD", "status": "claimed"})
	app, _ := testApp(f)
	args := append([]string{"issue", "split", "1476", "--live-change", "no"}, childFiles(t, leafSpec("first", "does one", nil), leafSpec("second", "does two", nil))...)
	if err := app.Dispatch(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	for i, r := range reqs {
		is, err := praxis.FromForm(map[string]any{"praxis": r})
		if err != nil {
			t.Fatal(err)
		}
		if is.K != i+1 || is.N != 2 || is.Parent != 1476 || is.Mutation == "" || len(is.Needs) == 0 || is.Why == "" || is.Approach == "" {
			t.Errorf("child %d: %+v", i+1, is)
		}
	}
}

func TestSplitWithABareChildIsRefusedBeforeAnyWrite(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	f.answer = created(f)
	seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "P", "delivers": "PD", "status": "claimed"})
	app, _ := testApp(f)
	args := append([]string{"issue", "split", "1476", "--live-change", "no"},
		childFiles(t, leafSpec("first", "does one", nil), leafSpec("second", "does two", map[string]any{"mutation": nil, "needs": nil}))...)
	err := app.Dispatch(context.Background(), args)
	if err == nil || !strings.Contains(err.Error(), "leaf_incomplete") || !strings.Contains(err.Error(), "mutation") {
		t.Fatalf("err = %v, want leaf_incomplete naming mutation", err)
	}
	if len(f.sets) != 0 {
		t.Fatalf("sets = %v, want none (no child created before the refusal)", f.sets)
	}
}

func TestNewPieceNeedsItsSections(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	var got map[string]any
	f.answer = func(id string, req map[string]any) map[string]any { got = req; return created(f)(id, req) }
	seedIssue(f, 1600, map[string]any{"topic": "Effort", "k": 0, "n": 2, "summary": "P", "delivers": "PD", "status": "claimed"})
	app, _ := testApp(f)
	err := app.Dispatch(context.Background(), strings.Fields(
		"issue new --topic Effort --k 1 --n 2 --parent 1600 --summary S --delivers D --live-change no"))
	if err == nil || !strings.Contains(err.Error(), "leaf_incomplete") {
		t.Fatalf("bare piece: err = %v, want leaf_incomplete", err)
	}
	if len(f.sets) != 0 {
		t.Fatalf("bare piece wrote %v", f.sets)
	}
	args := append([]string{"issue", "new", "--topic", "Effort", "--k", "1", "--n", "2", "--parent", "1600", "--summary", "S",
		"--delivers", "D", "--live-change", "no"}, leafFlags()...)
	if err := app.Dispatch(context.Background(), args); err != nil {
		t.Fatalf("full piece: %v", err)
	}
	if got["mutation"] != "drop the guard; the test fails; revert" || jsonOf(got["needs"]) != `["none"]` {
		t.Fatalf("request lost leaf keys: %s", jsonOf(got))
	}
}

func TestAdoptOfABareLeafIsRefusedWritingNothing(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	seedIssue(f, 1300, map[string]any{"topic": "Effort", "k": 0, "n": 1})
	seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 2, "summary": "P", "delivers": "PD", "status": "split", "children": []int{1300}})
	app, _ := testApp(f)
	spec := filepath.Join(t.TempDir(), "spec.json")
	b, _ := json.Marshal(map[string]any{"topic": "Effort", "k": 1, "n": 2, "parent": 1476, "summary": "S", "delivers": "D", "status": "claimed"})
	if err := os.WriteFile(spec, b, 0o644); err != nil {
		t.Fatal(err)
	}
	f.sets = nil
	err := app.Dispatch(context.Background(), []string{"issue", "adopt", "1300", "--spec", spec})
	if err == nil || !strings.Contains(err.Error(), "leaf_incomplete") {
		t.Fatalf("adopt bare leaf: err = %v, want leaf_incomplete", err)
	}
	if len(f.sets) != 0 {
		t.Fatalf("adopt bare leaf wrote %v", f.sets)
	}
}
