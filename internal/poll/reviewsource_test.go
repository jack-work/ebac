package poll

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/sdk/model"
)

// A reviewer-side keel critic reads the review of the critic it names, and
// only a keel critic on its own repo that is not itself reviewer-side, whose
// review names a reviewer role the critic's seat holds.
func TestReviewSourceFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "review-source", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name       string                     `json:"name"`
		Critic     model.Critic               `json:"critic"`
		Linked     *model.Critic              `json:"linked"`
		LinkedKeys map[string]json.RawMessage `json:"linked_keys"`
		LoadError  string                     `json:"load_error"`
		Seat       string                     `json:"seat"`
		Directory  identity.Directory         `json:"directory"`
		DirError   string                     `json:"dir_error"`
		Want       struct {
			Source string `json:"source"`
			Why    string `json:"why"`
		} `json:"want"`
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var loadErr error
			if c.LoadError != "" {
				loadErr = errors.New(c.LoadError)
			}
			if c.Linked != nil {
				c.Linked.Reads = c.LinkedKeys
			}
			dir := func() (identity.Directory, error) {
				if c.DirError != "" {
					return identity.Directory{}, errors.New(c.DirError)
				}
				return c.Directory, nil
			}
			got, why := ReviewSource(&c.Critic, c.Linked, loadErr, c.Seat, dir)
			source := "none"
			switch {
			case got == &c.Critic:
				source = "self"
			case got != nil && got == c.Linked:
				source = "linked"
			}
			if source != c.Want.Source || why != c.Want.Why {
				t.Errorf("got %s %q, want %s %q", source, why, c.Want.Source, c.Want.Why)
			}
		})
	}
}
