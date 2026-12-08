package model

import (
	"slices"
	"strings"
	"testing"
)

// A keel write critic's reach (repo, paths, writers) comes from its trusted authority only: the form's values are
// replaced and named, and a form never grants a writer. One row per arm of Authority.Apply's keel block.
func TestAuthorityPinsTheKeelReach(t *testing.T) {
	pinned := Authority{Source: "keel-threads", Mode: ModeKeel, Write: true,
		KeelRepo: "team/notes", KeelPaths: []string{"2026/12/07/pivot/**"}, KeelWriters: []string{"strategist"}}
	cases := []struct {
		description string
		authority   Authority
		form        KeelRef
		repo        string
		paths       []string
		writers     []string
		ignored     []string
	}{
		{"pinned, form agrees: trusted values, nothing named", pinned,
			KeelRef{Repo: "team/notes", Paths: []string{"2026/12/07/pivot/**"}},
			"team/notes", []string{"2026/12/07/pivot/**"}, []string{"strategist"}, nil},
		{"pinned, form widens the paths: trusted paths, keel.paths named", pinned,
			KeelRef{Repo: "team/notes", Paths: []string{"**"}},
			"team/notes", []string{"2026/12/07/pivot/**"}, []string{"strategist"}, []string{"keel.paths"}},
		{"pinned, form names another repo: trusted repo, keel.repo named", pinned,
			KeelRef{Repo: "team/other"},
			"team/notes", []string{"2026/12/07/pivot/**"}, []string{"strategist"}, []string{"keel.repo"}},
		{"pinned, form grants itself a writer: trusted writers, keel.writers named", pinned,
			KeelRef{Repo: "team/notes", Writers: []string{"*"}},
			"team/notes", []string{"2026/12/07/pivot/**"}, []string{"strategist"}, []string{"keel.writers"}},
		{"pinned with no paths: every path (empty), a form path list named", Authority{Mode: ModeKeel, Write: true, KeelRepo: "team/notes", KeelWriters: []string{"*"}},
			KeelRef{Repo: "team/notes", Paths: []string{"a/**"}},
			"team/notes", nil, []string{"*"}, []string{"keel.paths"}},
		{"not pinned: the form repo and paths stay for reading, no writer", Authority{Mode: ModeKeel},
			KeelRef{Repo: "team/notes", Paths: []string{"a/**"}},
			"team/notes", []string{"a/**"}, nil, nil},
		{"not pinned, form grants a writer: cleared and named", Authority{Mode: ModeKeel, Write: true},
			KeelRef{Repo: "team/notes", Writers: []string{"strategist"}},
			"team/notes", nil, nil, []string{"keel.writers"}},
		{"writers without a repo give no writer", Authority{Mode: ModeKeel, Write: true, KeelWriters: []string{"strategist"}},
			KeelRef{Repo: "team/notes"},
			"team/notes", nil, nil, nil},
	}
	for _, c := range cases {
		k := c.form
		w := &Critic{Name: "k", Mode: ModeKeel, Source: "keel-threads", Keel: &k}
		got := c.authority.Apply(w)
		var keelIgnored []string
		for _, f := range got {
			if strings.HasPrefix(f, "keel.") {
				keelIgnored = append(keelIgnored, f)
			}
		}
		if w.Keel.Repo != c.repo || !slices.Equal(w.Keel.Paths, c.paths) || !slices.Equal(w.Keel.Writers, c.writers) ||
			!slices.Equal(keelIgnored, c.ignored) {
			t.Errorf("%s: repo %q paths %v writers %v ignored %v; want %q %v %v %v", c.description,
				w.Keel.Repo, w.Keel.Paths, w.Keel.Writers, keelIgnored, c.repo, c.paths, c.writers, c.ignored)
		}
	}
}

// Strip never writes the trusted writers back to the seat-readable form.
func TestStripBlanksTheKeelWriters(t *testing.T) {
	w := &Critic{Keel: &KeelRef{Repo: "team/notes", Writers: []string{"strategist"}}}
	Strip(w)
	if w.Keel.Writers != nil || w.Keel.Repo != "team/notes" {
		t.Fatalf("keel after Strip: %+v", w.Keel)
	}
}

// A keel path is matched and signed only in canonical form; keel cleans paths before anchoring, so "a/../b" would
// otherwise pass a "a/**" prefix match and land outside "a". Accepting and rejecting rows; RED if a clause goes.
func TestKeelPathCanonical(t *testing.T) {
	for _, p := range []string{"a.md", "2026/12/07/pivot/tree.md", "a..b.md", ".hidden/x.md", "é/ü.md", "a]b[c/d.md"} {
		if why := KeelPathCanonical(p); why != "" {
			t.Errorf("%q refused: %s", p, why)
		}
	}
	for _, p := range []string{"", "/a.md", "./a.md", "a/./b.md", "a/../b.md", "../a.md", "..", ".", "a//b.md", "a/", "a/b/.."} {
		want := `path "` + p + `" is not canonical (relative, cleaned, no ./.. segments)`
		if why := KeelPathCanonical(p); why != want {
			t.Errorf("%q: %q, want %q", p, why, want)
		}
	}
}
