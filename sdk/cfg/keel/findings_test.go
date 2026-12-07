//go:build findings

package keel

import (
	"path"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/trigger"
)

func FuzzFindingKeelGlobCrossesSegments(f *testing.F) {
	for _, s := range [][2]string{
		{"*/*/*/*.md", "2026/12/06/note.md"},
		{"2026/*/*/design*.md", "2026/12/06/design-r2.md"},
		{"2026/03[^a]foo.md", "2026/03/foo.md"},
		{"a[^b]c", "a/c"},
		{"a?c", "a/c"},
		{"a[/]c", "a/c"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, g, p string) {
		if len(g) > 200 || len(p) > 200 || p == "" || strings.Contains(g, "**") {
			t.Skip()
		}
		if CheckPaths([]string{g}) != nil || trigger.CheckGlob(g) != nil {
			return
		}
		if k, tg := model.KeelPathMatches(p, []string{g}), trigger.Glob(g, p); k != tg {
			t.Fatalf("glob %q on %q: KeelPathMatches=%v trigger.Glob=%v", g, p, k, tg)
		}
	})
}

func FuzzFindingNametagWithBlankEdge(f *testing.F) {
	for _, s := range []string{
		"admin ⟩ admin", " admin ⟩ admin ", "a ⟩  b", "a  ⟩ b", "a ⟩ b ⟩ c", "⟩ b", "a ⟩ ", "a ⟩\u00a0b",
		"a\u3009b", "a > b", "a ⟩ b\n", "\u2003a ⟩ b", "Figaro abcd1234 ⟩ jack", "a ⟩ ⟩ b", "a⟩ b", "a ⟩b",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, n string) {
		if !IsNametag(n) {
			return
		}
		tr := strings.TrimSpace(n)
		alias, account, ok := strings.Cut(tr, NametagSep)
		if !ok || strings.TrimSpace(alias) == "" || strings.TrimSpace(account) == "" || strings.Contains(account, NametagSep) {
			t.Fatalf("IsNametag(%q) true but parts are alias=%q account=%q", n, alias, account)
		}
		if account != strings.TrimSpace(account) {
			t.Fatalf("IsNametag(%q): account %q has edge whitespace, so no keel comment (Signed=nametag, Author=account) can match it", n, account)
		}
		ref := &model.KeelRef{WaitingOn: []string{n}}
		if err := CheckNames(ref); err != nil {
			t.Fatalf("CheckNames refuses %q that IsNametag accepts: %v", n, err)
		}
	})
}

func FuzzFindingSubtreeIgnoresDotDot(f *testing.F) {
	for _, s := range [][2]string{
		{"2026/**", "2026/12/06/note.md"},
		{"2026/**", "2026/../2027/x.md"},
		{"2026/**", "2026//x.md"},
		{"2026/**", "2026/./x.md"},
		{"a/b/**", "a/b/../c"},
		{"/**", "/etc/x"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, g, p string) {
		dir, sub := strings.CutSuffix(g, "/**")
		if !sub || len(g) > 200 || len(p) > 200 || CheckPaths([]string{g}) != nil {
			t.Skip()
		}
		if !model.KeelPathMatches(p, []string{g}) {
			return
		}
		if c := path.Clean(p); !strings.HasPrefix(c, path.Clean(dir)+"/") {
			t.Fatalf("subtree %q matched %q, which normalizes to %q outside the directory", g, p, c)
		}
	})
}
