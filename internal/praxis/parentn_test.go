package praxis

import (
	"errors"
	"testing"
)

// #71hh (12-01): a split left the parent's n at 1 while its children carried
// k up to 3; the validator never compared a child's k with its parent's n.

func pieceUnder(k, n int) Issue {
	return Issue{Number: 5004, Topic: "Effort ledger live", K: k, N: n, Parent: 1476,
		Summary: "S", Delivers: "D", Status: Claimed}
}

func TestAChildWithKOverItsParentsNIsRefusedNamingBoth(t *testing.T) {
	err := Validate(pieceUnder(4, 4), &ParentState{Number: 1476, Open: true, Status: Split, N: 3})
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if r.Rule != "k_over_parent_n" || r.Detail != "child #5004 has k = 4, but its parent #1476 has n = 3" {
		t.Fatalf("refusal = %s: %s", r.Rule, r.Detail)
	}
	if r.AlarmKey() != "sync.alarm.praxis.k_over_parent_n" {
		t.Fatalf("alarm key = %s", r.AlarmKey())
	}
}

func TestAChildWithKAtItsParentsNIsAccepted(t *testing.T) {
	if err := Validate(pieceUnder(3, 3), &ParentState{Number: 1476, Open: true, Status: Split, N: 3}); err != nil {
		t.Fatalf("k = 3 under a parent with n = 3 refused: %v", err)
	}
}

func TestAChildUnderAParentOfUnknownNIsNotJudgedOnK(t *testing.T) {
	if err := Validate(pieceUnder(4, 4), &ParentState{Number: 1476, Open: true, Status: Split}); err != nil {
		t.Fatalf("parent n unknown (0): k = 4 refused: %v", err)
	}
}
