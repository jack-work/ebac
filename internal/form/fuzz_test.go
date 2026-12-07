package form

import (
	"path/filepath"
	"strings"
	"testing"
)

func FuzzFormIDPathsStayInsideTheStateDir(f *testing.F) {
	for _, s := range []string{"@0000003b238a81e418c148e1be03f5d3", "0123", "@../x", "../../etc/x", "@@a", "@", "", "a/b", "@a\x00b", "@.", "@..", "@a\\b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
		if strings.Contains(id, "/") {
			t.Skip()
		}
		root := "/state/ebac"
		s := &Store{Root: root}
		want := filepath.Join(root, localDir)
		for name, p := range map[string]string{
			"keel":    s.keelPath(id),
			"scout":   s.localPath(id),
			"prs":     s.prsPath(id),
			"refused": s.refusedPath(id),
		} {
			if filepath.Dir(p) != want {
				t.Fatalf("%s path for %q is %q, outside %q", name, id, p, want)
			}
		}
	})
}

func FuzzAuthorityPathStaysInItsDirectory(f *testing.F) {
	for _, s := range []string{"@0000003b238a81e418c148e1be03f5d3", "@../x", "a/b", "@.", "..", "@", "", "@@a", "@a\\b", "@a\x00"} {
		f.Add(s)
	}
	old := authorityDir
	authorityDir = "/state/ebac/authority"
	f.Cleanup(func() { authorityDir = old })
	f.Fuzz(func(t *testing.T, id string) {
		p, ok := authorityPath(id)
		if !ok {
			return
		}
		if filepath.Dir(p) != authorityDir || !strings.HasSuffix(p, ".json") {
			t.Fatalf("authorityPath(%q) = %q", id, p)
		}
	})
}
