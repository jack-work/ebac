package ghcache

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// #71ee (a live PR's shape, synthesized): a reviewer's CHANGES_REQUESTED older than the newest 30 reviews still
// stands. The deep read carries GitHub's latest opinionated reviews and its review decision; the cache keeps each
// reviewer's newest decisive state from them, and merge_ready refuses on either. RED if the old request is lost.
func pr71ee(t *testing.T, decision string) *PR {
	t.Helper()
	var reviews []any
	for i := 0; i < 30; i++ { // the newest 30: another reviewer's comments and approvals, all after the request
		state := "COMMENTED"
		if i == 29 {
			state = "APPROVED"
		}
		reviews = append(reviews, map[string]any{"author": map[string]any{"login": "reviewer-b"}, "state": state,
			"submittedAt": fmt.Sprintf("2026-11-30T10:%02d:00Z", i), "commit": map[string]any{"oid": "h2"}})
	}
	raw := map[string]any{"number": 7, "state": "OPEN", "headRefOid": "h2", "author": map[string]any{"login": "ours"},
		"reviews":        map[string]any{"totalCount": 31, "nodes": reviews},
		"reviewDecision": decision,
		"latestOpinionatedReviews": map[string]any{"totalCount": 2, "nodes": []any{
			map[string]any{"author": map[string]any{"login": "reviewer-a"}, "state": "CHANGES_REQUESTED", "submittedAt": "2026-11-29T09:00:00Z", "commit": map[string]any{"oid": "h1"}},
			map[string]any{"author": map[string]any{"login": "reviewer-b"}, "state": "APPROVED", "submittedAt": "2026-11-30T10:29:00Z", "commit": map[string]any{"oid": "h2"}},
		}},
	}
	var pr PR
	if err := json.Unmarshal(mustJSON(raw), &pr); err != nil {
		t.Fatal(err)
	}
	return &pr
}

func TestAnOldChangesRequestedPastTheNewest30Stands(t *testing.T) {
	g := GHOf(pr71ee(t, "CHANGES_REQUESTED"))
	want := map[string]RevAt{
		"reviewer-a": {State: "CHANGES_REQUESTED", Sha: "h1", At: "2026-11-29T09:00:00Z"},
		"reviewer-b": {State: "APPROVED", Sha: "h2", At: "2026-11-30T10:29:00Z"},
	}
	if !reflect.DeepEqual(g.Reviews, want) {
		t.Fatalf("reviews %v", g.Reviews)
	}
	if d := string(mustJSON(g)); !json.Valid([]byte(d)) || !containsJSON(d, `"review_decision":"CHANGES_REQUESTED"`) {
		t.Fatalf("the form's gh lacks the review decision: %s", d)
	}
}

// merge_ready refuses on GitHub's decision alone too (the opinions cut or unread).
func TestMergeReadyRefusesOnGitHubsDecision(t *testing.T) {
	pr := pr71ee(t, "CHANGES_REQUESTED")
	pr.Opinions.Nodes, pr.Opinions.TotalCount = nil, 0 // as if the opinions were not read
	g := readyGH()
	m := mergeCase{g: g, pr: pr}.run(t)
	if m == nil || !reflect.DeepEqual(m.Missing, []string{"GitHub's review decision: changes requested"}) {
		t.Fatalf("got %+v", m)
	}
	pr = pr71ee(t, "APPROVED")
	pr.Opinions.Nodes, pr.Opinions.TotalCount = nil, 0
	if m := (mergeCase{g: g, pr: pr}.run(t)); m == nil || !m.Ready {
		t.Fatalf("approved: %+v", m)
	}
}

func containsJSON(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A PR branch protection still wants a review for (REVIEW_REQUIRED) is not ready either. RED if it reads ready.
func TestMergeReadyRefusesWhileAReviewIsRequired(t *testing.T) {
	pr := pr71ee(t, "REVIEW_REQUIRED")
	pr.Opinions.Nodes, pr.Opinions.TotalCount = nil, 0
	m := mergeCase{g: readyGH(), pr: pr}.run(t)
	if m == nil || !reflect.DeepEqual(m.Missing, []string{"GitHub's review decision: a review is required"}) {
		t.Fatalf("got %+v", m)
	}
}
