package form

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func FuzzFormIDPathsStayInsideTheRuntimeDir(f *testing.F) {
	for _, s := range []string{"@0123456789abcdef0123456789abcdef", "0123", "@../x", "../../etc/x", "@@a", "@", "", "a/b", "@a\x00b", "@.", "@..", "@/abs", "@a\\b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
		root := "/state/ebac"
		s := &Store{Root: root}
		want := filepath.Join(root, localDir)
		for _, suffix := range []string{keelLocalSuffix, scoutSuffix, prsSuffix, refusedSuffix} {
			p, err := s.runtimePath(id, suffix)
			if strings.ContainsAny(id, "/.") && err == nil {
				t.Fatalf("form id %q was given the path %q", id, p)
			}
			if err == nil && (filepath.Dir(p) != want || !strings.HasSuffix(p, suffix)) {
				t.Fatalf("%s path for %q is %q, outside %q", suffix, id, p, want)
			}
		}
	})
}

func TestFormIDWithASlashNeverReachesTheDisk(t *testing.T) {
	var warn bytes.Buffer
	root := t.TempDir()
	s := &Store{Root: filepath.Join(root, "state"), Warn: &warn}
	id := "@../../escaped"
	if err := s.writeLocal(id, json.RawMessage(`{"cursor":"c1"}`)); err == nil {
		t.Fatalf("scout state written for %q", id)
	}
	if err := s.MarkStateRefused(id, errors.New("over budget"), nil); err == nil {
		t.Fatalf("refused marker written for %q", id)
	}
	if _, refused := s.StateRefused("@../other"); !refused {
		t.Fatalf("a form id that names no file read as not refused")
	}
	at := time.Date(2026, 12, 6, 1, 2, 3, 0, time.UTC)
	if err := s.NoteAlarmed(id, at); err == nil {
		t.Fatalf("alarm marker written for %q", id)
	}
	if r, refused := s.StateRefused(id); !refused || !r.AlarmedAt.Equal(at) {
		t.Fatalf("refused %v alarmed %s: the alarm held in memory was lost", refused, r.AlarmedAt)
	}
	if got := s.readLocal(id); got != nil || !strings.Contains(warn.String(), "cannot name a file") {
		t.Fatalf("read %s, warned %q", got, warn.String())
	}
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("file written: %s", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func FuzzAuthorityPathStaysInItsDirectory(f *testing.F) {
	for _, s := range []string{"@0123456789abcdef0123456789abcdef", "@../x", "a/b", "@.", "..", "@", "", "@@a", "@a\\b", "@a\x00"} {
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
