package praxis

import (
	"reflect"
	"testing"
)

// #157 part A (the owner, 12-04): titles carry the whole path from the root.

func TestTitleCarriesWholePath(t *testing.T) {
	cases := []struct {
		name string
		is   Issue
		want string
	}{
		{"root issue 0", Issue{Topic: "T", K: 0, N: 5, Summary: "S"}, "[T][0-5] S"},
		{"root-level piece", Issue{Topic: "T", K: 2, N: 5, Parent: 1, Summary: "S"}, "[T][2-5] S"},
		{"issue 0 under piece 2-5", Issue{Topic: "T", K: 0, N: 3, Parent: 2, Path: []Step{{2, 5}}, Summary: "S"}, "[T][2-5][0-3] S"},
		{"depth-2 leaf", Issue{Topic: "T", K: 1, N: 3, Parent: 3, Path: []Step{{2, 5}}, Summary: "S"}, "[T][2-5][1-3] S"},
		{"depth-3 leaf", Issue{Topic: "T", K: 1, N: 2, Parent: 4, Path: []Step{{2, 5}, {3, 3}}, Summary: "S"}, "[T][2-5][3-3][1-2] S"},
	}
	for _, c := range cases {
		if got := Title(c.is); got != c.want {
			t.Errorf("%s: Title = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAncestorPath(t *testing.T) {
	// nearest first: issue 0 [0-3] under piece [2-5] under the root issue 0 [0-5]
	chain := []Issue{{K: 0, N: 3}, {K: 2, N: 5}, {K: 0, N: 5}}
	if got := AncestorPath(chain); !reflect.DeepEqual(got, []Step{{2, 5}}) {
		t.Errorf("AncestorPath = %v, want [{2 5}]", got)
	}
	deeper := []Issue{{K: 0, N: 2}, {K: 3, N: 3}, {K: 0, N: 3}, {K: 2, N: 5}, {K: 0, N: 5}}
	if got := AncestorPath(deeper); !reflect.DeepEqual(got, []Step{{2, 5}, {3, 3}}) {
		t.Errorf("AncestorPath = %v, want [{2 5} {3 3}] (root first)", got)
	}
	if got := AncestorPath([]Issue{{K: 0, N: 5}}); len(got) != 0 {
		t.Errorf("a root-level piece: %v, want none", got)
	}
}

func TestPathRoundTripsThroughTheForm(t *testing.T) {
	is, err := FromForm(map[string]any{"praxis": map[string]any{
		"topic": "T", "k": 1.0, "n": 3.0, "parent": 3.0, "summary": "S", "delivers": "D", "status": "claimed",
		"path": []any{map[string]any{"k": 2.0, "n": 5.0}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(is.Path, []Step{{2, 5}}) {
		t.Errorf("path lost: %+v", is.Path)
	}
}
