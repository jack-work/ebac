package sched

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/wake"
	"github.com/jack-work/ebac/sdk/model"
)

type logEntry struct {
	kind string
	key  string
	at   time.Time
	only bool
}

func FuzzSchedulerWakeLedger(f *testing.F) {
	f.Add([]byte{0, 3, 2, 3})
	f.Add([]byte{0, 5, 3, 3, 3})
	f.Add([]byte{0, 4, 3, 2, 3, 6, 3})
	f.Add([]byte{0, 1, 0, 3, 2, 2, 2, 3, 0, 3})
	f.Add([]byte{5, 5, 0, 0, 3, 4, 3, 2, 2, 3, 6, 3})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 60 {
			t.Skip()
		}
		c := newClock()
		keys := []string{"example-repo-00000001", "example-repo-00000002"}
		var mu sync.Mutex
		var log []logEntry
		failNext, midWake := false, -1
		usedWakeAt := false
		var s *Scheduler
		run := func(ctx context.Context, name string, settle func([]model.Spend)) (bool, error) {
			mu.Lock()
			ks := wake.Keys(ctx)
			for _, k := range ks {
				log = append(log, logEntry{"take", k, c.now(), true})
			}
			if ks == nil {
				log = append(log, logEntry{"cadence", "", c.now(), false})
			}
			fail, mw := failNext, midWake
			failNext, midWake = false, -1
			mu.Unlock()
			if mw >= 0 {
				mu.Lock()
				log = append(log, logEntry{"report", keys[mw], c.now(), false})
				mu.Unlock()
				s.Wake(name, keys[mw])
			}
			if fail {
				mu.Lock()
				for _, k := range ks {
					log = append(log, logEntry{"report", k, c.now(), false})
				}
				mu.Unlock()
				return false, errors.New("write refused")
			}
			return false, nil
		}
		s = &Scheduler{
			List: func(context.Context) ([]*model.Critic, error) {
				return []*model.Critic{critic("c", 30*time.Minute)}, nil
			},
			Run:    run,
			Ledger: ledger(t, c),
			Now:    c.now,
			Jitter: func(d time.Duration) time.Duration { return d / 2 },
		}
		tickWait(s)
		report := func(k string) {
			mu.Lock()
			log = append(log, logEntry{"report", k, c.now(), false})
			mu.Unlock()
		}
		for _, op := range ops {
			arg := int(op / 8)
			switch op % 8 {
			case 0, 1:
				k := keys[int(op%8)]
				report(k)
				s.Wake("c", k)
			case 2:
				c.add(time.Duration(1+arg%10) * 500 * time.Millisecond)
			case 3:
				tickWait(s)
			case 4:
				mu.Lock()
				failNext = true
				mu.Unlock()
			case 5:
				mu.Lock()
				midWake = arg % 2
				mu.Unlock()
			case 6:
				c.add(31 * time.Minute)
			case 7:
				k := keys[arg%2]
				usedWakeAt = true
				report(k)
				s.WakeAt("c", k, c.now().Add(time.Duration(arg%5)*time.Second))
			}
		}
		for i := 0; i < 40; i++ {
			c.add(10 * time.Second)
			tickWait(s)
		}
		if w := s.Snapshot()["c"].Wake; len(w) != 0 {
			t.Fatalf("wake keys still pending after a drain of 400s: %v (ops %v)", w, ops)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, k := range keys {
			lastReport, lastTake := -1, -1
			for i, e := range log {
				if e.key == k && e.kind == "report" {
					lastReport = i
				}
				if e.key == k && e.kind == "take" {
					lastTake = i
				}
			}
			if lastReport >= 0 && lastReport > lastTake {
				cadenceAfter := false
				for _, e := range log[lastReport:] {
					cadenceAfter = cadenceAfter || e.kind == "cadence"
				}
				if !cadenceAfter {
					t.Fatalf("key %s reported at log %d but never written after it (ops %v): %v", k, lastReport, ops, log)
				}
			}
		}
		if usedWakeAt {
			return
		}
		last := map[string]time.Time{}
		for _, e := range log {
			switch e.kind {
			case "cadence":
			case "take":
				if prev, ok := last[e.key]; ok && e.at.Sub(prev) < DefaultWakeGap {
					t.Fatalf("key %s written at %s then again at %s: gap %s < %s (ops %v)", e.key, prev.Format("15:04:05.000"), e.at.Format("15:04:05.000"), e.at.Sub(prev), DefaultWakeGap, ops)
				}
				last[e.key] = e.at
			}
		}
		_ = fmt.Sprint
	})
}
