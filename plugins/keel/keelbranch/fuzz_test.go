package keelbranch

import (
	"strings"
	"testing"

	keel "github.com/jack-work/ebac/plugins/keel/keel"
)

func FuzzKeyOf(f *testing.F) {
	for _, s := range [][2]string{
		{"work/", "work/alice/fix-parser"}, {"work/", "work/a.b/c"}, {"work/", "work//x"}, {"work/", "work/a/"},
		{"work/", "work/a/x/y/z"}, {"", "a/b"}, {"work/", "work/-a/b"}, {"work/", "work/é/ü"}, {"work/", "work/\x00/b"},
		{"work/", "work/" + strings.Repeat("a", 60) + "/" + strings.Repeat("b", 60)},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, prefix, ref string) {
		key, ok := KeyOf(prefix, ref)
		if !ok {
			if key != "" {
				t.Fatalf("not ok but key %q", key)
			}
			return
		}
		if len(key) > 100 || key == "" || key[0] == '-' || !strings.Contains(key, "--") {
			t.Fatalf("KeyOf(%q,%q)=%q breaks the key shape", prefix, ref, key)
		}
		if strings.Trim(key, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			t.Fatalf("KeyOf(%q,%q)=%q has characters outside [a-z0-9-]", prefix, ref, key)
		}
		if again, _ := KeyOf(prefix, ref); again != key {
			t.Fatalf("KeyOf is not deterministic")
		}
	})
}

func FuzzMineThread(f *testing.F) {
	f.Add("main..work/a/b", "", "work/a/b", "0123456789abcdef0123")
	f.Add("a...b", "abcdef0123456", "b", "abcdef0123456789")
	f.Add("..", "", "", "")
	f.Add("", "abcdefg", "x", "")
	f.Fuzz(func(t *testing.T, span, rev, name, commit string) {
		var th keel.Thread
		th.Origin.Span, th.Origin.Rev = span, rev
		got := mineThread(th, name, []string{commit})
		if span == "" && len(rev) < 7 && got {
			t.Fatalf("thread with no span and rev %q claimed", rev)
		}
	})
}
