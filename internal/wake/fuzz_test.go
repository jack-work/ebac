package wake

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func FuzzFormDeltaPaths(f *testing.F) {
	f.Add([]byte(`{"patch":{"object":{"Set":{"want":1},"Update":{"gh":{"object":{"Set":{"title":"x"}}}}}}}`))
	f.Add([]byte(`{"object":{"Delete":{"a.b":null},"Update":{"a":{"object":{"Set":{"b":1}}}}}}`))
	f.Add([]byte(`{"scalar":1}`))
	f.Add([]byte(`{"object":null}`))
	f.Add([]byte(`{"patch":null}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"object":{"Update":{"":{"object":{"Set":{"":1}}}}}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		paths, err := Paths(json.RawMessage(raw))
		if err != nil {
			return
		}
		again, err := Paths(json.RawMessage(raw))
		if err != nil || strings.Join(again, "|") != strings.Join(paths, "|") {
			t.Fatalf("Paths is not deterministic for %q", raw)
		}
		for _, p := range paths {
			if p == "" {
				continue
			}
			if w := model.GHCacheWakes(p); w {
				if i := strings.LastIndex(p, "."); i > 0 && !model.GHCacheWakes(p[:i]) {
					t.Fatalf("GHCacheWakes(%q) but not its parent %q", p, p[:i])
				}
			}
		}
		for _, key := range []string{model.GoalBeatListWake, model.GHCacheRegisterWake, "example-repo-00000001"} {
			var woke, moved int
			w := &Watcher{Out: io.Discard, Wake: func(c, k string) { woke++ }, Moved: func(c, k string) { moved++ }}
			w.delta("c", key, json.RawMessage(raw))
			if woke > 1 || moved > 1 {
				t.Fatalf("one delta woke %d times, moved %d times (key %s)", woke, moved, key)
			}
			if key == model.GoalBeatListWake && woke == 1 {
				top := false
				for _, p := range paths {
					if h, _, _ := strings.Cut(p, "."); h == model.GoalBeatListKey {
						top = true
					}
				}
				if !top {
					t.Fatalf("goal beat woken by a delta that does not touch %s: %v", model.GoalBeatListKey, paths)
				}
			}
		}
	})
}
