package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/sdk/model"
)

// verdictHeadCase is one row of testdata/verdict-head/cases.json: the heads
// keel answers per ref (a ref absent is keel's 404), and either an ebac
// verdict (the review key, --rev) or an ebac review (--doc, --ref). want_reads
// is every ref whose head was read, want_record the fields of the verdict or
// review key written, want_error the refusal. The roster is fixed: aria 1
// holds the reviewer role, aria 9 the author role.
type verdictHeadCase struct {
	Name       string                 `json:"name"`
	Op         string                 `json:"op"`
	KeelHeads  map[string]string      `json:"keel_heads"`
	Review     model.KeelReviewConfig `json:"review"`
	Rev        string                 `json:"rev"`
	Doc        string                 `json:"doc"`
	Ref        string                 `json:"ref"`
	WantReads  []string               `json:"want_reads"`
	WantRecord map[string]any         `json:"want_record"`
	Want       string                 `json:"want_error"`
}

type fakeHeads struct {
	heads map[string]string
	reads []string
}

func (f *fakeHeads) RefHead(_ context.Context, _ *model.Critic, ref, _ string) (string, error) {
	f.reads = append(f.reads, ref)
	h, ok := f.heads[ref]
	if !ok {
		return "", errors.New(`404 unknown revision "` + ref + `"`)
	}
	return h, nil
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
	w := &model.Critic{Name: "rv-0001", FormID: "@00000000000000000000000000003f11", Mode: model.ModeKeel,
		Keel: &model.KeelRef{Repo: "example-org/ledger"}}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			f := &fakeHeads{heads: c.KeelHeads}
			var rec any
			var err error
			switch c.Op {
			case "verdict":
				rec, err = newVerdict(context.Background(), f, d, w, c.Review, a(1), "reviewer", c.Rev, "pass", "", "2031-04-02T10:00:00Z")
			case "review":
				rec, err = newReview(context.Background(), f, d, w, a(9), c.Doc, c.Ref, "builder", []string{"reviewer"}, "2031-04-02T10:00:00Z")
			default:
				t.Fatalf("op %q", c.Op)
			}
			switch {
			case c.Want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case c.Want != "" && (err == nil || !strings.Contains(err.Error(), c.Want)):
				t.Errorf("got %v, want refused with %q", err, c.Want)
			}
			if reads := append([]string{}, f.reads...); !reflect.DeepEqual(reads, append([]string{}, c.WantReads...)) {
				t.Errorf("read the heads of %q, want %q", reads, c.WantReads)
			}
			if c.Want == "" {
				var got map[string]any
				_ = json.Unmarshal(model.MustJSON(rec), &got)
				for k, want := range c.WantRecord {
					if !reflect.DeepEqual(got[k], want) {
						t.Errorf("record %s = %v, want %v", k, got[k], want)
					}
				}
			}
		})
	}
}
