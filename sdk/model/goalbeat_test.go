package model

import (
	"encoding/json"
	"reflect"
	"testing"
)

// #137: the goal list a seat writes (beat.goal_prs) reads as unique positive
// PR numbers in order; every unreadable token is named, never silently
// dropped; an over-long list is cut at GoalBeatMaxList and said.
func TestGoalListRows(t *testing.T) {
	long := ""
	for i := 1; i <= 52; i++ {
		long += " " + itoa(1000+i)
	}
	for _, c := range []struct {
		name, raw string
		list      []int
		bad       []string
	}{
		{"spaces", `{"goal_prs":"101 202 303"}`, []int{101, 202, 303}, nil},
		{"commas, hashes, duplicates", `{"goal_prs":"#101, 202,101"}`, []int{101, 202}, nil},
		{"a JSON list", `{"goal_prs":[101,202]}`, []int{101, 202}, nil},
		{"bad tokens named", `{"goal_prs":"abc 101 -4 0"}`, []int{101}, []string{`"abc" is not a PR number`, `"-4" is not a PR number`, `"0" is not a PR number`}},
		{"no list key", `{"other":"1"}`, nil, nil},
		{"absent", ``, nil, nil},
		{"not an object", `"101"`, nil, []string{"not an object"}},
		{"neither string nor list", `{"goal_prs":{"a":1}}`, nil, []string{"not a string or a list of numbers"}},
		{"over the bound", `{"goal_prs":"` + long[1:] + `"}`, seq(1001, 1050), []string{"more than 50 PRs: #1051 and after"}},
	} {
		list, bad := GoalList(json.RawMessage(c.raw))
		if !reflect.DeepEqual(list, c.list) || !reflect.DeepEqual(bad, c.bad) {
			t.Errorf("%s: list %v bad %q; want %v %q", c.name, list, bad, c.list, c.bad)
		}
	}
}

// The cache's child key a goal beat looks a PR up by (literal: the GitHub
// cache names its forms ebac-gh-cache-widget-pr-<n>).
func TestGHCachePRKey(t *testing.T) {
	for repo, want := range map[string]string{"acme/widget": "widget-pr-5", "Acme/My.Repo": "my-repo-pr-5", "o/A_b": "a-b-pr-5"} {
		if got := GHCachePRKey(repo, 5); got != want {
			t.Errorf("%s: %q want %q", repo, got, want)
		}
	}
}

// A goal beat is woken only for a PR of its repo on the list it last read.
func TestGoalBeatTakes(t *testing.T) {
	w := &Critic{Name: "g", Source: SourceGoalBeat, DiscoverRepo: "acme/widget"}
	if w.GoalBeatTakes("acme", "widget", 101) {
		t.Fatal("taken before any list was read")
	}
	w.Runtime.GoalBeat = &GoalBeatState{Listed: []int{101, 202}}
	for _, c := range []struct {
		owner, repo string
		n           int
		want        bool
	}{{"acme", "widget", 101, true}, {"ACME", "Widget", 202, true}, {"acme", "widget", 303, false}, {"acme", "other", 101, false}} {
		if got := w.GoalBeatTakes(c.owner, c.repo, c.n); got != c.want {
			t.Errorf("%s/%s#%d: %v want %v", c.owner, c.repo, c.n, got, c.want)
		}
	}
	pr := &Critic{Name: "p", Mode: ModeReview, DiscoverRepo: "acme/widget"}
	pr.Runtime.GoalBeat = &GoalBeatState{Listed: []int{101}}
	if pr.GoalBeatTakes("acme", "widget", 101) {
		t.Fatal("a github-pr critic was taken as a goal beat")
	}
}

func seq(a, b int) []int {
	var out []int
	for i := a; i <= b; i++ {
		out = append(out, i)
	}
	return out
}

func itoa(n int) string { return string(MustJSON(n)) }
