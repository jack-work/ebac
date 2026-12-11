package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/sdk/model"
)

// verdictHeadCase is one row of testdata/verdict-head/cases.json: the
// review key, the head keel answered for its ref ("" when unread), and
// either the --rev of an ebac verdict or the --ref of an ebac review, with
// the refusal wanted ("" accepts). The roster is fixed: aria 1 holds the
// reviewer role, aria 9 the author role.
type verdictHeadCase struct {
	Name     string                 `json:"name"`
	Op       string                 `json:"op"`
	Review   model.KeelReviewConfig `json:"review"`
	KeelHead string                 `json:"keel_head"`
	Rev      string                 `json:"rev"`
	Ref      string                 `json:"ref"`
	Want     string                 `json:"want_error"`
}

func TestVerdictHeadFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "verdict-head", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []verdictHeadCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	a := func(n int) string { return fmt.Sprintf("%032x", n) }
	rf, kf := "@000000a59578e0502343dbd0f6679c7c", "@000000a900000000000000000000000a"
	d := identity.Directory{
		Forms:  map[string][]string{"reviewer": {rf}, "builder": {kf}},
		Holder: map[string]string{rf: a(1), kf: a(9)},
		Parent: map[string]string{a(1): "", a(9): ""},
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var err error
			switch c.Op {
			case "verdict":
				_, err = verdictGuard(d, a(1), "reviewer", c.Rev, c.KeelHead, c.Review)
			case "review":
				err = reviewGuard(d, a(9), "builder", c.Ref, []string{"reviewer"})
			default:
				t.Fatalf("op %q", c.Op)
			}
			switch {
			case c.Want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.Want != "" && (err == nil || !strings.Contains(err.Error(), c.Want)):
				t.Errorf("got %v, want refused with %q", err, c.Want)
			}
		})
	}
}
