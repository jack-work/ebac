package praxis

import (
	"reflect"
	"testing"
)

// A piece directly under an issue 0 takes its n from that issue 0 (the stack it sits in), not
// from its own form: a piece that was split before the split rule moved to issue 0s carries its
// children's count as its own n (a live record read [3-11] for piece 3 of 7). Values invented.

func TestPositionNUnderAnIssueZeroIsTheParentsN(t *testing.T) {
	parent := Issue{K: 0, N: 7}
	if got := PositionN(Issue{K: 3, N: 11}, &parent); got != 7 {
		t.Errorf("piece 3 under an issue 0 of n 7 with its own n 11: %d, want 7", got)
	}
	if got := PositionN(Issue{K: 3, N: 7}, &parent); got != 7 {
		t.Errorf("a consistent piece: %d, want 7", got)
	}
}

func TestPositionNKeepsItsOwnUnderAPieceOrWithoutAParent(t *testing.T) {
	piece := Issue{K: 2, N: 15}
	if got := PositionN(Issue{K: 4, N: 15}, &piece); got != 15 {
		t.Errorf("a piece under a piece keeps its own n: %d, want 15", got)
	}
	if got := PositionN(Issue{K: 4, N: 15}, nil); got != 15 {
		t.Errorf("no parent known: %d, want 15", got)
	}
	zero := Issue{K: 0, N: 0}
	if got := PositionN(Issue{K: 2, N: 9}, &zero); got != 9 {
		t.Errorf("an issue 0 with no n gives nothing to take: %d, want 9", got)
	}
	if got := PositionN(Issue{K: 0, N: 4}, &Issue{K: 0, N: 7}); got != 4 {
		t.Errorf("an issue 0 keeps its own n (its stack size): %d, want 4", got)
	}
}

func TestAncestorPathTakesEachPiecesNFromItsIssueZero(t *testing.T) {
	// nearest first: piece [4-15] under piece 2 (own form n 15, its children's count) under the
	// root issue 0 of n 7: the path is [2-7][4-15]
	chain := []Issue{{K: 4, N: 15}, {K: 2, N: 15}, {K: 0, N: 7}}
	if got := AncestorPath(chain); !reflect.DeepEqual(got, []Step{{2, 7}, {4, 15}}) {
		t.Errorf("AncestorPath = %v, want [{2 7} {4 15}]", got)
	}
	// piece 3 (own form n 11) directly under the root of n 7: [3-7]
	if got := AncestorPath([]Issue{{K: 3, N: 11}, {K: 0, N: 7}}); !reflect.DeepEqual(got, []Step{{3, 7}}) {
		t.Errorf("AncestorPath = %v, want [{3 7}]", got)
	}
	// the topmost ancestor has no known parent: its own n stands
	if got := AncestorPath([]Issue{{K: 3, N: 11}}); !reflect.DeepEqual(got, []Step{{3, 11}}) {
		t.Errorf("AncestorPath = %v, want [{3 11}]", got)
	}
}
