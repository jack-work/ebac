package keel

import (
	"path"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/trigger"
)

func FuzzPathGlobs(f *testing.F) {
	for _, s := range [][2]string{
		{"*/*/*/*.md", "2026/12/06/note.md"},
		{"2026/**", "2026/12/06/note.md"},
		{"2026/03[^a]foo.md", "2026/03/foo.md"},
		{"2026/0[^x]*", "2026/03/foo.md"},
		{"a[^b]c", "a/c"},
		{"2026/**", "2026/../../x"},
		{"/**", "/etc/x"},
		{"**/x", "a/x"},
		{"a/**", "a"},
		{"*", ""},
		{"[", "a"},
		{`a\/**`, "a/b"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, g, p string) {
		if len(g) > 200 || len(p) > 200 {
			t.Skip()
		}
		if CheckPaths([]string{g}) != nil {
			return
		}
		got := model.KeelPathMatches(p, []string{g})
		if dir, sub := strings.CutSuffix(g, "/**"); sub && !strings.ContainsAny(dir, "*?[\\") {
			if want := strings.HasPrefix(p, dir+"/") || pathMatch(g, p); got != want {
				t.Fatalf("subtree %q on %q: got %v", g, p, got)
			}
			return
		}
		if strings.Contains(g, "**") {
			t.Fatalf("CheckPaths accepted %q with an inner **", g)
		}
		if got != pathMatch(g, p) {
			t.Fatalf("KeelPathMatches(%q,%q)=%v differs from path.Match", p, g, got)
		}
	})
}

func pathMatch(g, p string) bool { ok, _ := path.Match(g, p); return ok }

func FuzzKeelGlobVersusTriggerGlob(f *testing.F) {
	for _, s := range [][2]string{
		{"*/*/*/*.md", "2026/12/06/note.md"},
		{"2026/*/*/design*.md", "2026/12/06/design-r2.md"},
		{"a?c", "a/c"},
		{"a*c", "a/c"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, g, p string) {
		if len(g) > 200 || len(p) > 200 || p == "" || strings.Contains(g, "**") || strings.Contains(g, "[") {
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

func FuzzNametagCheck(f *testing.F) {
	for _, s := range []string{
		"admin ⟩ admin", " admin ⟩ admin ", "a  ⟩ b", "a ⟩ b ⟩ c", "⟩ b", "a ⟩ ", "a ⟩\u00a0b",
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
			t.Skip()
		}
		ref := &model.KeelRef{WaitingOn: []string{n}}
		if err := CheckNames(ref); err != nil {
			t.Fatalf("CheckNames refuses %q that IsNametag accepts: %v", n, err)
		}
	})
}

func FuzzSubtreeStaysInsideItsDirectory(f *testing.F) {
	for _, s := range [][2]string{
		{"2026/**", "2026/12/06/note.md"},
		{"2026/**", "2026/12/x.md"},
		{"a/b/**", "a/b/c"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, g, p string) {
		dir, sub := strings.CutSuffix(g, "/**")
		if !sub || len(g) > 200 || len(p) > 200 || path.Clean(p) != p || dir == "" || path.Clean(dir) != dir || CheckPaths([]string{g}) != nil {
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
