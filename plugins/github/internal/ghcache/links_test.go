package ghcache

import (
	"encoding/json"
	"testing"
	"time"
)

func mintedPraxis(t *testing.T, children map[string]string, over map[string]any) map[string]any {
	t.Helper()
	t0 := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	gh, st := &createGH{}, &State{}
	createRound(t, gh, st, ask(over), t0, children)
	c := &creator{s: &syncer{gh: gh, logf: func(string, ...any) {}}, st: st, reg: map[string]any{}}
	c.s.ctx = t.Context()
	c.p = Pass{Reviewers: testRV, Now: t0.Add(time.Minute), Auth: scopeAuth("example/repo"), Ours: "ours", Children: children, Critic: "gh-cache"}
	c.s.p = c.p
	fws := c.issues(ask(over))
	if len(fws) != 1 {
		t.Fatalf("round 2 minted %d forms, want 1", len(fws))
	}
	var px map[string]any
	if err := json.Unmarshal(fws[0].Set["praxis"], &px); err != nil {
		t.Fatal(err)
	}
	return px
}

// issue-trees: a minted issue form names its parent's form, only when that form exists.
func TestAMintedIssueNamesItsParentsForm(t *testing.T) {
	held := map[string]string{"repo-issue-1000": "@0000000000000000000000000000100a"}
	if px := mintedPraxis(t, held, map[string]any{"parent": 1000}); px["parent_form"] != "@0000000000000000000000000000100a" {
		t.Fatalf("parent held: parent_form = %v", px["parent_form"])
	}
	if px := mintedPraxis(t, map[string]string{}, map[string]any{"parent": 1000}); px["parent_form"] != nil {
		t.Fatalf("parent without a form: parent_form = %v, want none", px["parent_form"])
	}
	if px := mintedPraxis(t, held, map[string]any{"parent_form": "@00000000000000000000000000000bad"}); px["parent_form"] != nil {
		t.Fatalf("no parent, a parent_form asked: parent_form = %v, want none", px["parent_form"])
	}
}

func TestAParentNamedAsTextStillFindsItsForm(t *testing.T) {
	held := map[string]string{"repo-issue-1000": "@0000000000000000000000000000100a"}
	if px := mintedPraxis(t, held, map[string]any{"parent": "#1000"}); px["parent_form"] != "@0000000000000000000000000000100a" {
		t.Fatalf("parent_form = %v", px["parent_form"])
	}
}
