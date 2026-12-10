package poll

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/sdk/model"
)

type reviewCheckCase struct {
	Name       string                     `json:"name"`
	Critic     model.Critic               `json:"critic"`
	OwnKeys    map[string]json.RawMessage `json:"own_keys"`
	Linked     *model.Critic              `json:"linked"`
	LinkedKeys map[string]json.RawMessage `json:"linked_keys"`
	LoadError  string                     `json:"load_error"`
	Key        string                     `json:"key"`
	KeyError   string                     `json:"key_error"`
	Stamps     []struct {
		Keys string `json:"keys"`
		Over string `json:"over"`
		Role string `json:"role"`
	} `json:"stamps"`
	Seat      string              `json:"seat"`
	Directory *identity.Directory `json:"directory"`
	DirError  string              `json:"dir_error"`
	Want      struct {
		Keys        []string               `json:"keys"`
		ReviewFrom  string                 `json:"review_from"`
		VerdictFrom string                 `json:"verdict_from"`
		ReviewCheck *model.KeelReviewCheck `json:"review_check"`
		Logs        []string               `json:"logs"`
		KeyError    string                 `json:"key_error"`
	} `json:"want"`
}

// stamp signs a review key, or one role's verdict, with key over the named
// critic's form and name, as ebac review and ebac verdict do.
func (c *reviewCheckCase) stamp(t *testing.T, key []byte) {
	for _, s := range c.Stamps {
		keys, over := c.OwnKeys, &c.Critic
		if s.Keys == "linked" {
			keys = c.LinkedKeys
		}
		if s.Over == "linked" {
			over = c.Linked
		}
		if s.Role == "" {
			var cfg model.KeelReviewConfig
			if err := json.Unmarshal(keys["review"], &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.Stamp = identity.Stamp(key, model.KeelConfigStampFields(over.FormID, over.Name, over.Keel.Repo, cfg)...)
			keys["review"] = model.MustJSON(cfg)
			continue
		}
		vs := map[string]model.KeelVerdict{}
		if err := json.Unmarshal(keys["verdict"], &vs); err != nil {
			t.Fatal(err)
		}
		v := vs[s.Role]
		v.Stamp = identity.Stamp(key, model.KeelVerdictStampFields(over.FormID, over.Name, s.Role, v)...)
		vs[s.Role] = v
		keys["verdict"] = model.MustJSON(vs)
	}
}

// The keys a keel critic's round is handed: its own, or the linked critic's
// review and verdicts with the core's check of them, and never the own review
// keys of a critic whose link is refused.
func TestReviewCheckFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "review-check", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []reviewCheckCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			key := []byte(c.Key)
			c.stamp(t, key)
			w := c.Critic
			w.Reads = c.OwnKeys
			in := reviewReads{
				Seat: c.Seat,
				Key: func() ([]byte, error) {
					if c.KeyError != "" {
						return nil, errors.New(c.KeyError)
					}
					return key, nil
				},
				Dir: func() (identity.Directory, error) {
					if c.DirError != "" {
						return identity.Directory{}, errors.New(c.DirError)
					}
					if c.Directory == nil {
						return identity.Directory{}, nil
					}
					return *c.Directory, nil
				},
			}
			if c.Linked != nil {
				c.Linked.Reads = c.LinkedKeys
				in.Linked = c.Linked
			}
			if c.LoadError != "" {
				in.LoadErr = errors.New(c.LoadError)
			}
			out := reviewKeys(&w, in)

			var names []string
			for k := range out.Keys {
				names = append(names, k)
			}
			sort.Strings(names)
			if !reflect.DeepEqual(names, c.Want.Keys) && !(len(names) == 0 && len(c.Want.Keys) == 0) {
				t.Errorf("keys %v, want %v", names, c.Want.Keys)
			}
			from := func(k string) string {
				switch got := string(out.Keys[k]); {
				case got == "":
					return ""
				case got == string(c.LinkedKeys[k]):
					return "linked"
				case got == string(c.OwnKeys[k]):
					return "own"
				}
				return "other"
			}
			if got := from("review"); got != c.Want.ReviewFrom {
				t.Errorf("review from %q, want %q", got, c.Want.ReviewFrom)
			}
			if got := from("verdict"); got != c.Want.VerdictFrom {
				t.Errorf("verdict from %q, want %q", got, c.Want.VerdictFrom)
			}
			var chk *model.KeelReviewCheck
			if raw, ok := out.Keys[model.KeelReviewCheckKey]; ok {
				chk = &model.KeelReviewCheck{}
				if err := json.Unmarshal(raw, chk); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(chk, c.Want.ReviewCheck) {
				t.Errorf("review_check %s, want %s", model.MustJSON(chk), model.MustJSON(c.Want.ReviewCheck))
			}
			if !reflect.DeepEqual(out.Logs, c.Want.Logs) && !(len(out.Logs) == 0 && len(c.Want.Logs) == 0) {
				t.Errorf("logs %q, want %q", out.Logs, c.Want.Logs)
			}
			keyErr := ""
			if out.KeyErr != nil {
				keyErr = out.KeyErr.Error()
			}
			if keyErr != c.Want.KeyError {
				t.Errorf("key error %q, want %q", keyErr, c.Want.KeyError)
			}
		})
	}
}
