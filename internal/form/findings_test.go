//go:build findings

package form

import (
	"path/filepath"
	"testing"
)

func FuzzFindingFormIDPathsEscapeTheRuntimeDir(f *testing.F) {
	for _, s := range []string{"@0000003b238a81e418c148e1be03f5d3", "0123", "@../x", "../../etc/x", "@@a", "@", "", "a/b", "@a\x00b", "@.", "@..", "@/abs"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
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
