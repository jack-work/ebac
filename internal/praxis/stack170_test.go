package praxis

import (
	"strings"
	"testing"
)

// #170 (12-04): a SPLIT PIECE (k >= 1 with children) renders its "## Stack" too, with whole-path child
// lines; before, only an issue 0 did, so a split piece such as [4-15] listed none. The fixture has the
// shape of a live split piece (k 4 of 15, two children, one done).

func splitPiece() Issue {
	return Issue{
		Number: 3030, Topic: "Example topic", K: 4, N: 15, Parent: 1313, Status: Split,
		Summary:  "keep a turn's own tier in the stored record",
		Delivers: "a continuation carries the turn's tier on any pod",
		Children: []Child{
			{Number: 3628, K: 2, Summary: "the no-header call renders the tier from the record", Status: Claimed},
			{Number: 3627, K: 1, Summary: "the stored record carries the turn's tier", Status: Done},
		},
	}
}

func TestASplitPieceRendersItsStack(t *testing.T) {
	b := Body(splitPiece())
	for _, want := range []string{
		"\n## Stack\n",
		"- [4-15][1-2] #3627 the stored record carries the turn's tier (done)\n",
		"- [4-15][2-2] #3628 the no-header call renders the tier from the record (claimed)\n",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("body lacks %q:\n%s", want, b)
		}
	}
	if s := SplitComment(splitPiece(), exampleSig); !strings.Contains(s, "split into a stack of 2 pieces") || !strings.Contains(s, "- [4-15][1-2] #3627") {
		t.Errorf("split comment:\n%s", s)
	}
}

func TestStackLinesCarryTheWholePath(t *testing.T) {
	// an issue 0 under piece [2-5] lists its pieces as [2-5][k-n]
	sub := Issue{Topic: "T", K: 0, N: 2, Parent: 9, Path: []Step{{2, 5}}, Summary: "S", Delivers: "D", Status: Split,
		Children: []Child{{Number: 11, K: 1, Summary: "a", Status: Claimed}, {Number: 12, K: 2, Summary: "b", Status: Claimed}}}
	if b := Body(sub); !strings.Contains(b, "- [2-5][1-2] #11 a (claimed)\n") || !strings.Contains(b, "- [2-5][2-2] #12 b (claimed)\n") {
		t.Errorf("stack lines without the whole path:\n%s", b)
	}
	// a root issue 0 is unchanged: [k-n] only
	root := sub
	root.Parent, root.Path = 0, nil
	if b := Body(root); !strings.Contains(b, "- [1-2] #11 a (claimed)\n") {
		t.Errorf("root stack line:\n%s", b)
	}
	// an unsplit leaf lists no stack
	leaf := Issue{Topic: "T", K: 1, N: 2, Parent: 9, Summary: "S", Delivers: "D", Status: Claimed}
	if strings.Contains(Body(leaf), "## Stack") {
		t.Errorf("a leaf rendered a stack:\n%s", Body(leaf))
	}
}
