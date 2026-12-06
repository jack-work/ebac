package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// issue-trees: parent_form names a form only the sync knows exists, so no praxis verb writes it.
func TestAdoptNeverWritesAParentForm(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	seedIssue(f, 1300, map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "S", "delivers": "D", "status": "claimed"})
	app, _ := testApp(f)
	spec := filepath.Join(t.TempDir(), "spec.json")
	b, _ := json.Marshal(map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "S", "delivers": "D", "status": "claimed",
		"parent_form": "@00000000000000000000000000000bad"})
	if err := os.WriteFile(spec, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.Dispatch(context.Background(), []string{"issue", "adopt", "1300", "--spec", spec}); err != nil {
		t.Fatal(err)
	}
	if v, ok := f.forms["@ebac-gh-cache-repo-issue-1300"]["praxis.parent_form"]; ok {
		t.Fatalf("adopt wrote parent_form %v: only the sync names a form", v)
	}
}
