//go:build findings

package poll

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func FuzzFindingFigBackoffFileWithNegativeAttempt(f *testing.F) {
	f.Add([]byte(`{"attempt":2,"until":"2026-12-06T00:00:00Z"}`))
	f.Add([]byte(`{"attempt":-1}`))
	f.Add([]byte(`{"attempt":-9223372036854775808}`))
	f.Add([]byte(`{"attempt":9223372036854775807}`))
	f.Add([]byte(`garbage`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, content []byte) {
		dir := t.TempDir()
		p := figBackoffPath(dir, "keel-fuzz")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, content, 0o644); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
		b, err := noteFigFailure(dir, "keel-fuzz", now, fmt.Errorf("unreachable"), func(n int64) int64 { return 0 })
		if err != nil {
			return
		}
		if !b.Until.After(now) || b.Until.Sub(now) > figBackoffCap {
			t.Fatalf("backoff until %s from now %s", b.Until, now)
		}
	})
}
