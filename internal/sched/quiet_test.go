package sched

import (
	"context"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

type round1 struct {
	lasts time.Duration
	quiet bool
	err   error
}

func quietSched(t *testing.T, c *clock, every time.Duration, script *[]round1, ran *int) *Scheduler {
	s := sched(c, ledger(t, c), newFake(), critic("feed", every))
	s.Jitter = func(time.Duration) time.Duration { return 0 }
	s.Run = func(ctx context.Context, name string, settle func([]model.Spend)) (bool, error) {
		r := (*script)[*ran]
		*ran++
		c.add(r.lasts)
		return r.quiet, r.err
	}
	return s
}

func runOne(s *Scheduler) {
	s.Tick(context.Background())
	s.Wait()
}

func TestDefaultsOfTheQuietRearm(t *testing.T) {
	if DefaultMinHold != 5*time.Second || DefaultQuickQuiet != 3 {
		t.Fatalf("min hold %s quick quiet %d", DefaultMinHold, DefaultQuickQuiet)
	}
}

func TestAHeldQuietRoundIsDueAgainAtOnce(t *testing.T) {
	c := newClock()
	ran := 0
	script := []round1{{30 * time.Second, true, nil}, {30 * time.Second, true, nil}}
	s := quietSched(t, c, 45*time.Second, &script, &ran)
	runOne(s)
	e := s.Snapshot()["feed"]
	if !e.Next.Equal(c.now()) {
		t.Fatalf("next %s, now %s", e.Next, c.now())
	}
	runOne(s)
	if ran != 2 {
		t.Fatalf("the re-armed round did not start on the next tick: %d rounds", ran)
	}
}

func TestARoundThatDidWorkKeepsTheInterval(t *testing.T) {
	c := newClock()
	ran := 0
	script := []round1{{2 * time.Second, false, nil}}
	s := quietSched(t, c, 45*time.Second, &script, &ran)
	runOne(s)
	if got := s.Snapshot()["feed"].Next.Sub(c.now()); got != 45*time.Second {
		t.Fatalf("next in %s, want 45s", got)
	}
}

func TestAFailedRoundKeepsTheIntervalWhateverItClaimed(t *testing.T) {
	c := newClock()
	ran := 0
	script := []round1{{30 * time.Second, true, context.DeadlineExceeded}}
	s := quietSched(t, c, 45*time.Second, &script, &ran)
	runOne(s)
	e := s.Snapshot()["feed"]
	if got := e.Next.Sub(c.now()); got != 45*time.Second || e.Err == "" {
		t.Fatalf("next in %s, err %q", got, e.Err)
	}
}

func TestQuickQuietRoundsFallBackToTheIntervalAndAHeldOneRestoresTheRearm(t *testing.T) {
	c := newClock()
	ran := 0
	var script []round1
	for i := 0; i < 8; i++ {
		script = append(script, round1{0, true, nil})
	}
	script = append(script, round1{30 * time.Second, true, nil}, round1{0, true, nil})
	s := quietSched(t, c, 45*time.Second, &script, &ran)
	next := func() time.Duration { return s.Snapshot()["feed"].Next.Sub(c.now()) }
	for i := 1; i <= DefaultQuickQuiet; i++ {
		runOne(s)
		if next() != 0 {
			t.Fatalf("quick quiet round %d: next in %s, want at once", i, next())
		}
	}
	for i := DefaultQuickQuiet + 1; i <= DefaultQuickQuiet+3; i++ {
		runOne(s)
		if next() != 45*time.Second {
			t.Fatalf("quick quiet round %d: next in %s, want 45s", i, next())
		}
		c.add(45 * time.Second)
	}
	for ran < 8 {
		c.add(45 * time.Second)
		runOne(s)
	}
	c.add(45 * time.Second)
	runOne(s)
	if next() != 0 {
		t.Fatalf("a held quiet round: next in %s, want at once", next())
	}
	runOne(s)
	if next() != 0 {
		t.Fatalf("the first quick round after a held one: next in %s, want at once", next())
	}
}
