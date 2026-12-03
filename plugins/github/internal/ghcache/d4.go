package ghcache

import "strings"

// #71gg D4 (#107): a mark splits into FORM fields (what a deep read must follow at once) and CHECK fields (the
// checks digest, the rollup and merge_state, which move every few minutes while CI runs). A CHECK-only move is read
// deep once CI settles, or at most every ChecksStuckEvery while it never does; never during the churn.

// formMoved says whether a FORM field differs: head, updatedAt, state, draft, mergeable, or an issue's comment count.
func formMoved(a, b Mark) bool {
	return a.Head != b.Head || a.UpdatedAt != b.UpdatedAt || a.State != b.State || a.Draft != b.Draft ||
		a.Mergeable != b.Mergeable || a.Comments != b.Comments
}

// checksSettled says whether a checks digest ("run:SUCCESS=4,status:PENDING=1") has no count in a pending state
// (StateOf's "pending": PENDING, QUEUED, IN_PROGRESS, WAITING, REQUESTED, EXPECTED). No checks is settled.
func checksSettled(digest string) bool {
	if digest == "" {
		return true
	}
	for _, part := range strings.Split(digest, ",") {
		_, rest, _ := strings.Cut(part, ":")
		state, _, _ := strings.Cut(rest, "=")
		if StateOf[state] == "pending" {
			return false
		}
	}
	return true
}
