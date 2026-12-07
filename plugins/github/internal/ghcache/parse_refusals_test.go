package ghcache

import "testing"

// Found by FuzzParseTitle and FuzzParseBody: an empty title tag became a topic "", and "#0" (or a number
// past int) became a link to issue 0.
func TestParseTitleSkipsEmptyTags(t *testing.T) {
	var p Parsed
	ParseTitle(&p, "[ ] [a][b] chore!: y")
	if len(p.Topics) != 2 || p.Topics[0] != "a" || p.Topics[1] != "b" {
		t.Fatalf("topics %q, want [a b]", p.Topics)
	}
}

func TestParseBodyLinksOnlyRealIssueNumbers(t *testing.T) {
	var p Parsed
	ParseBody(&p, "closes #0\nfixes #99999999999999999999\npart of #0\ndesign #000\nfixes #12")
	if len(p.Links.Fixes) != 1 || p.Links.Fixes[0] != 12 || len(p.Links.PartOf) != 0 || len(p.Links.Design) != 0 {
		t.Fatalf("links %+v, want fixes [12] only", p.Links)
	}
}
