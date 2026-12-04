package praxis

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// #157 part B (12-04): a leaf is created (and adopted) only with
// the leaf sections; the sync's re-render of an existing issue never refuses for them.

func rule(err error) Rule {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Rule
	}
	return ""
}

func fullLeaf() Issue {
	return Issue{
		Topic: "T", K: 1, N: 3, Parent: 3, Summary: "S", Delivers: "D", Status: InProgress, Path: []Step{{2, 5}}, LiveChange: LiveNo,
		Why:          "why this piece exists",
		Approach:     "how it is done",
		Files:        []string{"a/b.go: the change"},
		Needs:        []string{"none"},
		Verify:       []string{"cargo test -p x -- the_test"},
		Mutation:     "drop the guard in b.go:10; the_test fails at its first assertion; revert",
		MustNotBreak: []string{"golden turns.json"},
		Size:         "about 40 lines, 1 code file",
		Risks:        []string{"a caller depends on the old order"},
	}
}

func TestNewLeafNeedsItsSections(t *testing.T) {
	if err := ValidateNew(fullLeaf(), nil); err != nil {
		t.Fatalf("a new leaf with every section: %v", err)
	}
	bare := fullLeaf()
	bare.Why, bare.Approach, bare.Files, bare.Needs, bare.Verify, bare.Mutation = "", "", nil, nil, nil, ""
	bare.MustNotBreak, bare.Size, bare.Risks = nil, "", nil
	err := ValidateNew(bare, nil)
	if r := rule(err); r != RuleLeafIncomplete {
		t.Fatalf("a new bare leaf: rule %q (%v), want %q", r, err, RuleLeafIncomplete)
	}
	for _, s := range []string{"files", "needs", "verify", "mutation", "must_not_break", "size", "why", "approach", "risks"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("refusal %q does not name %s", err, s)
		}
	}
	for _, drop := range []func(*Issue){
		func(i *Issue) { i.Verify = nil },
		func(i *Issue) { i.Mutation = " " },
		func(i *Issue) { i.Needs = []string{""} },
		func(i *Issue) { i.Why = "" },
		func(i *Issue) { i.Risks = nil },
		func(i *Issue) { i.K = 2 }, // still a leaf; why/approach/risks are required on every piece
	} {
		one := fullLeaf()
		drop(&one)
		if one.K == 2 {
			one.Why = ""
		}
		if r := rule(ValidateNew(one, nil)); r != RuleLeafIncomplete {
			t.Errorf("a new leaf missing one section: rule %q, want %q", r, RuleLeafIncomplete)
		}
	}
	// a non-code leaf says why it has no mutation
	nc := fullLeaf()
	nc.Mutation = "none: a doc-only piece"
	if err := ValidateNew(nc, nil); err != nil {
		t.Errorf("mutation 'none: <reason>': %v", err)
	}
	// a new issue 0 needs none of them; an existing (re-rendered) bare leaf keeps syncing
	zero := bare
	zero.K, zero.Parent, zero.Path, zero.Status = 0, 0, nil, Claimed
	if err := ValidateNew(zero, nil); err != nil {
		t.Errorf("a new issue 0: %v", err)
	}
	if err := Validate(bare, nil); err != nil {
		t.Errorf("re-rendering an existing bare leaf: %v", err)
	}
}

func TestLeafSectionsRender(t *testing.T) {
	b := Body(fullLeaf())
	for _, h := range []string{"## Why this piece exists", "## Approach", "## Files", "## Needs", "## Verify", "Red mutation:", "## Must not break", "## Size", "## Risks"} {
		if !strings.Contains(b, h) {
			t.Errorf("body has no %q:\n%s", h, b)
		}
	}
	if i, j := strings.Index(b, "## Why this piece exists"), strings.Index(b, "## Files"); i < 0 || j < i {
		t.Errorf("Why must come before Files:\n%s", b)
	}
}

func TestAdoptedLeafNeedsItsSections(t *testing.T) {
	bare := fullLeaf()
	bare.Mutation, bare.Size = "", ""
	if r := rule(ValidateUpdate(bare, nil)); r != RuleLeafIncomplete {
		t.Fatalf("an adopted bare leaf: rule %q, want %q", r, RuleLeafIncomplete)
	}
	if err := ValidateUpdate(fullLeaf(), nil); err != nil {
		t.Fatalf("an adopted full leaf: %v", err)
	}
}

func TestLeafKeysRoundTripThroughTheForm(t *testing.T) {
	is, err := FromForm(map[string]any{"praxis": map[string]any{
		"topic": "T", "k": 1.0, "n": 3.0, "parent": 3.0, "summary": "S", "delivers": "D", "status": "claimed",
		"needs": "none", "mutation": "m", "why": "w", "approach": "a",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(is.Needs, []string{"none"}) || is.Mutation != "m" || is.Why != "w" || is.Approach != "a" {
		t.Errorf("form keys lost: %+v", is)
	}
}
