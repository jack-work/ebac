//go:build findings

package praxis

import (
	"strings"
	"testing"
)

func TestFindingTextFieldsForgeMarkersAndSplitTheTitle(t *testing.T) {
	forged := "x\n" + Marker("ffffffffffff")
	for name, is := range map[string]Issue{
		"summary":  {Topic: "t", N: 1, Summary: forged, Delivers: "d", Status: Claimed, ID: "0123456789ab"},
		"delivers": {Topic: "t", N: 1, Summary: "s", Delivers: forged, Status: Claimed, ID: "0123456789ab"},
		"contract": {Topic: "t", N: 1, Summary: "s", Delivers: "d", Contract: forged, Status: Claimed, ID: "0123456789ab"},
		"why":      {Topic: "t", N: 1, Summary: "s", Delivers: "d", Why: forged, Status: Claimed, ID: "0123456789ab"},
	} {
		r, err := Render(is, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := strings.Count(r.Body, "<!-- praxis-id:"); n != 1 {
			t.Errorf("%s: body carries %d praxis-id markers, want 1", name, n)
		}
		if strings.Contains(r.Title, "\n") {
			t.Errorf("%s: title spans lines: %q", name, r.Title)
		}
	}
}
