package model

// Fuzz properties of the model's parsers and key makers (scripts/fuzz.sh runs every target).

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// FuzzParsePRRef: an accepted reference names a real PR: owner and repo non-empty and free of '/',
// number > 0, and its owner/repo#n spelling parses back to the same PR.
func FuzzParsePRRef(f *testing.F) {
	for _, s := range []string{
		"acme/widget#41", "https://github.com/acme/widget/pull/41", "https://ghe.example/acme/widget/pulls/7/",
		" acme/widget#1 ", "a/b#0", "a/b#-3", "/#1", "a/b/c#1", "https://x/pull/1", "https://h/o/r/pull/x",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParsePRRef(s)
		if err != nil {
			return
		}
		if r.Owner == "" || r.Repo == "" {
			t.Fatalf("ParsePRRef(%q) accepted an empty owner or repo: %+v", s, r)
		}
		if strings.Contains(r.Owner, "/") || strings.Contains(r.Repo, "/") {
			t.Fatalf("ParsePRRef(%q) accepted a '/' inside owner or repo: %+v", s, r)
		}
		if r.Number <= 0 {
			t.Fatalf("ParsePRRef(%q) accepted PR number %d (must be > 0)", s, r.Number)
		}
		back, err := ParsePRRef(fmt.Sprintf("%s/%s#%d", r.Owner, r.Repo, r.Number))
		if err != nil || back.Owner != r.Owner || back.Repo != r.Repo || back.Number != r.Number {
			t.Fatalf("ParsePRRef(%q) = %+v does not round-trip through owner/repo#n: %+v, %v", s, r, back, err)
		}
	})
}

// FuzzPrFormKey: a PR form key is one path segment (no '.').
func FuzzPrFormKey(f *testing.F) {
	f.Add("acme", "widget.js", 41)
	f.Add("a.b", "c", 1)
	f.Fuzz(func(t *testing.T, owner, repo string, n int) {
		if k := PrFormKey(MakePRKey(owner, repo, n)); strings.Contains(k, ".") {
			t.Fatalf("PrFormKey(%q/%q#%d) = %q still holds a '.'", owner, repo, n, k)
		}
	})
}

var queueKeyShape = regexp.MustCompile(`^queue\.[a-z]+-[a-z]+$`)

// FuzzQueueEntryKey: the key is queue.<word>-<word> and the same id always names the same entry.
func FuzzQueueEntryKey(f *testing.F) {
	f.Add("acme/widget#961000")
	f.Add("")
	f.Fuzz(func(t *testing.T, id string) {
		k := QueueEntryKey(id)
		if !queueKeyShape.MatchString(k) || k != QueueEntryKey(id) {
			t.Fatalf("QueueEntryKey(%q) = %q (want stable queue.<word>-<word>)", id, k)
		}
	})
}

// FuzzQueueEntryPraxisID: any bytes are read without a panic; a valid entry gives back its praxis_id.
func FuzzQueueEntryPraxisID(f *testing.F) {
	f.Add([]byte(`{"praxis_id":"widget#1","state":"posted"}`))
	f.Add([]byte(`{"praxis_id":7}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, b []byte) {
		got := QueueEntryPraxisID(json.RawMessage(b))
		var e struct {
			PraxisID string `json:"praxis_id"`
		}
		if json.Unmarshal(b, &e) == nil && got != e.PraxisID {
			t.Fatalf("QueueEntryPraxisID(%q) = %q, want %q", b, got, e.PraxisID)
		}
	})
}
