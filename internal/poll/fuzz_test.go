package poll

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

func FuzzDeliverNeverDuplicatesOrLosesAWake(f *testing.F) {
	f.Add([]byte{0, 1, 2, 4})
	f.Add([]byte{0, 1, 5, 8, 4})
	f.Add([]byte{0, 5, 5, 5, 5, 5, 8, 4})
	f.Add([]byte{3, 7, 8, 7, 8, 4, 0, 6, 8, 4})
	f.Add([]byte{0, 4, 0, 4, 1, 4, 2, 4, 8, 4})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 80 {
			t.Skip()
		}
		routes := []string{"", "@000000b1", "@000000b2"}
		const alert = "@000000a4"
		failing := map[string]bool{}
		noHolder := map[string]bool{}
		sentIDs := map[string]int{}
		w := &model.Critic{Name: "keel-fuzz", FormID: "@crit", Source: "keel-threads", PingEverySec: 60}
		w.Keel = &model.KeelRef{AlertRole: alert}
		p := &Poller{Out: io.Discard,
			Send: func(_ context.Context, to string, _ string) error {
				if failing[to] {
					return fmt.Errorf("refused")
				}
				for _, e := range w.Runtime.PendingEvents {
					sentIDs[e.Comment]++
				}
				return nil
			},
			Holder: func(_ context.Context, to string) bool { return !noHolder[to] }}
		next, failures := 0, 0
		var wakeIDs []string
		advance := func() {
			w.Runtime.NextRetryAt = time.Time{}
			w.Runtime.LastPing = w.Runtime.LastPing.Add(-time.Hour)
		}
		deliver := func(fail, hold string) {
			clear(failing)
			clear(noHolder)
			if fail != "" {
				failing[fail] = true
			}
			if hold != "" {
				noHolder[hold] = true
			}
			before := len(w.Runtime.PendingEvents)
			_ = before
			if err := p.Deliver(context.Background(), w, nil); err != nil {
				failures++
				if strings.Contains(err.Error(), "giving up") {
					t.Skip()
				}
			}
		}
		for _, op := range ops {
			switch {
			case op%9 <= 3:
				id := fmt.Sprintf("c%d", next)
				next++
				tier := model.TierRecord
				if op/9%2 == 0 {
					tier = model.TierWake
					wakeIDs = append(wakeIDs, id)
				}
				ev := model.Event{Kind: model.EvCommentNew, Tier: tier, PR: "notes/x", Comment: id, Route: routes[int(op/18)%3], Path: "p/" + id}
				if len(w.Runtime.PendingEvents) == 0 {
					w.Runtime.PendingSince = time.Now().UTC()
				}
				w.Runtime.PendingEvents = MergeEvents(w.Runtime.PendingEvents, []model.Event{ev})
			case op%9 == 4:
				deliver("", "")
			case op%9 == 5 && failures < 3:
				deliver(routes[1], "")
			case op%9 == 6 && failures < 3:
				deliver(alert, "")
			case op%9 == 7:
				deliver("", routes[2])
			case op%9 == 8:
				advance()
			}
		}
		for i := 0; i < 3; i++ {
			advance()
			deliver("", "")
		}
		for id, n := range sentIDs {
			if n > 1 {
				t.Fatalf("event %s was sent %d times", id, n)
			}
		}
		for _, id := range wakeIDs {
			if sentIDs[id] != 1 {
				t.Fatalf("wake event %s sent %d times; pending %d, ops %v", id, sentIDs[id], len(w.Runtime.PendingEvents), ops)
			}
		}
		if len(w.Runtime.PendingEvents) != 0 {
			t.Fatalf("pending after a clean drain: %+v (ops %v)", w.Runtime.PendingEvents, ops)
		}
	})
}

func FuzzRouteGroupsConserveEvents(f *testing.F) {
	f.Add([]byte{0, 1, 2, 0, 1}, "@def")
	f.Add([]byte{}, "")
	f.Fuzz(func(t *testing.T, routes []byte, def string) {
		names := []string{"", "@a", "@b", "@c"}
		var evs []model.Event
		for i, r := range routes {
			evs = append(evs, model.Event{Comment: fmt.Sprint(i), Route: names[int(r)%len(names)]})
		}
		groups := routeGroups(evs, def)
		total, seen := 0, map[string]bool{}
		for _, g := range groups {
			if seen[g.target] {
				t.Fatalf("target %q in two groups", g.target)
			}
			seen[g.target] = true
			prev := -1
			for _, e := range g.events {
				n := 0
				fmt.Sscan(e.Comment, &n)
				if n <= prev {
					t.Fatalf("group %q reorders events", g.target)
				}
				prev = n
				want := e.Route
				if want == "" {
					want = def
				}
				if want != g.target {
					t.Fatalf("event routed %q sits in group %q", want, g.target)
				}
			}
			total += len(g.events)
		}
		if total != len(evs) {
			t.Fatalf("%d events in, %d grouped", len(evs), total)
		}
	})
}

func FuzzBackoffBounds(f *testing.F) {
	f.Add(0)
	f.Add(1)
	f.Add(1 << 40)
	f.Add(-7)
	f.Fuzz(func(t *testing.T, attempt int) {
		if attempt > 1<<20 {
			t.Skip()
		}
		d := backoffFor(attempt)
		if d < baseBackoff || d > maxBackoff {
			t.Fatalf("backoffFor(%d)=%s outside [%s,%s]", attempt, d, baseBackoff, maxBackoff)
		}
		if attempt >= 1 && backoffFor(attempt+1) < d {
			t.Fatalf("backoff shrank from attempt %d", attempt)
		}
		if attempt < 1 {
			return
		}
		fd := figBackoffDelay(attempt, func(n int64) int64 { return n - 1 })
		if attempt >= 1 && (fd <= 0 || fd > figBackoffCap) {
			t.Fatalf("figBackoffDelay(%d)=%s", attempt, fd)
		}
	})
}

func FuzzRoundLockStaysInItsDirectory(f *testing.F) {
	for _, s := range []string{"keel-notes", "../x", "a/b", "..", ".", "", "a\x00b", "archived-x", "Archived-x", "é", strings.Repeat("a", 65)} {
		f.Add(s)
	}
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, name string) {
		unlock, _, err := lockRound(dir, name)
		if err != nil {
			return
		}
		unlock()
		if model.ValidName(name) != nil {
			t.Fatalf("lockRound took the invalid name %q", name)
		}
		if filepath.Dir(filepath.Join(dir, "locks", name+".lock")) != filepath.Join(dir, "locks") {
			t.Fatalf("lock for %q leaves the locks dir", name)
		}
	})
}

func FuzzFigBackoffFileSurvivesAnyContent(f *testing.F) {
	f.Add([]byte(`{"attempt":2,"until":"2026-12-06T00:00:00Z"}`))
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
		var peek figBackoff
		if json.Unmarshal(content, &peek) == nil && (peek.Attempt < 0 || peek.Attempt == math.MaxInt) {
			t.Skip()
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
