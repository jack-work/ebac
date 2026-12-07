//go:build findings

package ghcache

import (
	"testing"

	praxisstd "github.com/jack-work/ebac/internal/praxis"
)

func TestFindingNewlineInSummaryBreaksTitleParsing(t *testing.T) {
	is := praxisstd.Issue{Topic: "t", N: 3, K: 0, Summary: "one\ntwo", Delivers: "d", Status: praxisstd.Claimed}
	r, err := praxisstd.Render(is, nil)
	if err != nil {
		t.Fatal(err)
	}
	var p Parsed
	ParseTitle(&p, r.Title)
	if p.Stack == nil || len(p.Topics) != 1 {
		t.Fatalf("title %q parsed to stack %v topics %v: the cache loses the stack position", r.Title, p.Stack, p.Topics)
	}
}

func TestFindingStackShapedTopicIsReadAsTheStackPosition(t *testing.T) {
	is := praxisstd.Issue{Topic: "2-2", N: 5, K: 0, Summary: "s", Delivers: "d", Status: praxisstd.Claimed}
	r, err := praxisstd.Render(is, nil)
	if err != nil {
		t.Fatal(err)
	}
	var p Parsed
	ParseTitle(&p, r.Title)
	if p.Stack == nil || p.Stack.N != 5 || len(p.Topics) != 1 || p.Topics[0] != "2-2" {
		t.Fatalf("title %q parsed to stack %+v topics %v, want stack n=5 and topic 2-2", r.Title, p.Stack, p.Topics)
	}
}
