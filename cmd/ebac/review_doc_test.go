package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ebac review refuses a doc that would put its own lines into a wake, before
// it reads any critic.
func TestReviewRefusesAControlCharacterInTheDoc(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "review-doc", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, Doc, Want string }
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Setenv("FIGARO_NO_SELF_SPAWN", "1")
			g := globals{caller: "0000000000000000000000000000c0de", figaro: filepath.Join(t.TempDir(), "absent.sock")}
			err := cmdReview(context.Background(), g, []string{"--critic", "rv-0001", "--doc", c.Doc, "--ref", "refs/scratch/lane/look", "--reviewers", "rv-0001-1", "--author-role", "Lane Quill"})
			if err == nil || !strings.Contains(err.Error(), c.Want) {
				t.Fatalf("error %v, want one holding %q", err, c.Want)
			}
		})
	}
}
