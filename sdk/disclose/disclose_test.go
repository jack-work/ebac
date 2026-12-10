package disclose

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDisclosure(t *testing.T) {
	restore := SetTermsForTest(TestList + "\\bfigaro\\b\n")
	defer restore()
	for _, tc := range []struct{ body, want string }{
		{"Fixed at 1a2b3c4; the local CI run is green and the failing test now passes.", ""},
		{"Reviewed by Figaro agent on behalf of Jack", ""},
		{"FIGARO checked this", ""},
		{"verified on the hubnode stack", "hubnode"},
		{"routed via WIDGETBOX", "WIDGETBOX"},
		{"the boat keeled over; a stewardship model", ""},
		{"from docs/teamnotes/x.md", "teamnotes"},
		{"d6761919 forked it", ""},
		{"branch d6761919, a fork of the parent", ""},
		{"d6761919 is the seat that ran it", "d6761919"},
	} {
		got := Disclosure(tc.body)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%q: got %q, want a refusal naming %q", tc.body, got, tc.want)
		}
	}
}

type loadCase struct {
	Name  string            `json:"name"`
	Env   *string           `json:"env"`
	Files map[string]string `json:"files"`
	Body  string            `json:"body"`
	Want  struct {
		StartError string `json:"start_error"`
		Refusal    string `json:"refusal"`
	} `json:"want"`
}

// Without the deployment's list, unset or empty, no forge text leaves: ebac
// ships no list of its own to fall back on.
func TestLoadFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "load", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []loadCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == EnvList && c.Env != nil {
					return *c.Env
				}
				return ""
			}
			read := func(p string) ([]byte, error) {
				if s, ok := c.Files[p]; ok {
					return []byte(s), nil
				}
				return nil, fmt.Errorf("no such file %s", p)
			}
			ts, err := loadTerms(getenv, read)
			if c.Want.StartError != "" {
				if err == nil || !strings.Contains(err.Error(), c.Want.StartError) {
					t.Fatalf("start error %v, want one holding %q", err, c.Want.StartError)
				}
				return
			}
			if err != nil {
				t.Fatalf("start error %v", err)
			}
			old := discloseTerms
			discloseTerms = ts
			defer func() { discloseTerms = old }()
			got := Disclosure(c.Body)
			if (c.Want.Refusal == "") != (got == "") || !strings.Contains(got, c.Want.Refusal) {
				t.Errorf("refusal %q, want one holding %q", got, c.Want.Refusal)
			}
		})
	}
}
