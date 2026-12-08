package keel

import (
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func TestIsNametag(t *testing.T) {
	for n, want := range map[string]bool{
		"admin ⟩ admin":     true,
		"Reviewer ⟩ admin":  true,
		" admin ⟩ admin ":   true,
		"admin":             false,
		"Reviewer":          false,
		"":                  false,
		"admin⟩admin":       false,
		" ⟩ admin":          false,
		"admin ⟩ ":          false,
		"admin ⟩ admin ⟩ x": false,
		"admin > admin":     false,
	} {
		if got := IsNametag(n); got != want {
			t.Errorf("IsNametag(%q) = %v, want %v", n, got, want)
		}
	}
}

// The live design-review critic of 12-06 was made with --waiting-on admin
// --self Reviewer: neither matches "admin ⟩ admin" or "Reviewer ⟩ admin".
func TestCheckNamesRefusesTheBareNamesOfTheLiveCritic(t *testing.T) {
	err := CheckNames(&model.KeelRef{WaitingOn: []string{"admin"}, Self: []string{"Reviewer"}})
	if err == nil {
		t.Fatal("bare waiting-on and self passed")
	}
	for _, want := range []string{`--waiting-on "admin"`, `--self "Reviewer"`, "nametag", "never wakes"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if err := CheckNames(&model.KeelRef{WaitingOn: []string{"admin ⟩ admin"}, Self: []string{"Reviewer ⟩ admin"}}); err != nil {
		t.Fatalf("exact nametags refused: %v", err)
	}
	if err := CheckNames(&model.KeelRef{WaitingOn: []string{"admin ⟩ admin"}}); err != nil {
		t.Fatalf("no self refused: %v", err)
	}
	if err := CheckNames(&model.KeelRef{WaitingOn: []string{"admin ⟩ admin"}, Self: []string{"Reviewer"}}); err == nil || strings.Contains(err.Error(), "--waiting-on") {
		t.Fatalf("one bare self: %v", err)
	}
}

func TestCheckPaths(t *testing.T) {
	for g, ok := range map[string]bool{
		"2030/03/03/widget-design.md":         true,
		"*/*/*/widget-design*.md":             true,
		"2030/*/*/widget-design*.md":          true,
		"doc/**":                              true,
		"README.md":                           true,
		"[0-9][0-9][0-9][0-9]/*/*/design*.md": true,
		"[":                                   false,
		"a[b":                                 false,
		`dir\`:                                false,
		"**":                                  false,
		"**/widget-design*.md":                false,
		"2030/**/widget-design*.md":           false,
		"2026/*/**":                           false,
		"2026/**/**":                          false,
	} {
		err := CheckPaths([]string{g})
		if (err == nil) != ok {
			t.Errorf("CheckPaths(%q) = %v, want ok %v", g, err, ok)
		}
	}
	if err := CheckPaths(nil); err != nil {
		t.Fatalf("no globs: %v", err)
	}
}

// What each configuration watches: the six exact files the live critic was
// given, and the one glob that also takes every later revision and year.
func TestDatedNoteGlobWatchesEveryRevision(t *testing.T) {
	exact := []string{
		"2030/03/03/widget-design.md",
		"2030/03/04/widget-design-r2.md", "2030/03/04/widget-design-r3.md", "2030/03/04/widget-design-r4.md",
		"2030/03/05/widget-design-r5.md", "2030/03/05/widget-design-r6.md",
	}
	later := []string{"2030/03/05/widget-design-r7.md", "2030/03/05/widget-design-r8.md", "2030/03/08/widget-design-r12.md", "2027/01/02/widget-design-r13.md"}
	other := []string{"2030/03/01/other-plan.md", "2030/03/05/widget-design-r5.md.orig", "2030/03/05/notes/widget-design-r9.md", "widget-design.md"}

	for _, glob := range [][]string{{"*/*/*/widget-design*.md"}, {"2030/*/*/widget-design*.md"}} {
		for _, p := range exact {
			if !model.KeelPathMatches(p, glob) {
				t.Errorf("%v misses %s", glob, p)
			}
		}
		for _, p := range later[:3] {
			if !model.KeelPathMatches(p, glob) {
				t.Errorf("%v misses the later revision %s", glob, p)
			}
		}
		for _, p := range other {
			if model.KeelPathMatches(p, glob) {
				t.Errorf("%v takes %s", glob, p)
			}
		}
	}
	if model.KeelPathMatches(later[3], []string{"2030/*/*/widget-design*.md"}) {
		t.Error("a 2026 glob took a 2027 file")
	}
	if !model.KeelPathMatches(later[3], []string{"*/*/*/widget-design*.md"}) {
		t.Error("the year-free glob missed a 2027 file")
	}
	if model.KeelPathMatches("2030/03/05/widget-design-r5.md", []string{"2030/**/widget-design*.md"}) {
		t.Error("** in the middle matched two segments: path.Match treats it as *")
	}
}
