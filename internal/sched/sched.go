// Package sched is ebacd's scheduler: it runs every live critic's round at
// its interval in one long-running process (it replaces one systemd timer
// per critic). Each round first reserves its estimated spend on the critic's
// credential from the budget ledger; a short bucket defers the round to the
// bucket's refill time. A bounded pool runs the rounds, a critic never runs
// twice at once, and a round past its deadline gives its pool slot back.
package sched

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/ebac/internal/budget"
	"github.com/jack-work/ebac/internal/wake"
	"github.com/jack-work/ebac/sdk/model"
)

// Defaults. Each is pinned by a test that states the number.
const (
	DefaultPool         = 4
	DefaultRoundTimeout = 10 * time.Minute
	// DefaultListEvery is how often the critic set is re-read: a new critic
	// starts within this, a removed one stops.
	DefaultListEvery = time.Minute
	// defaultEst is the first estimate of a critic never settled.
	defaultEst = 1
	// DefaultWakeDelay and DefaultWakeGap: a seat's change is written 1 s
	// after it (within 2 s on the 1 s tick), one entity at most once per 5 s.
	DefaultWakeDelay = time.Second
	DefaultWakeGap   = 5 * time.Second
	// MaxOverdueSpread caps the start spread of an OVERDUE critic (firstDue):
	// a 1 h critic seen overdue at a restart or a resume runs within 5 min,
	// not up to an hour later (a 1 h critic lost ~2 h to 3 restarts, 12-06;
	// gh-cache resumed 12-09 waited past its hour). The budget ledger still
	// defers a round whose bucket is short, so the cap cannot drain it.
	MaxOverdueSpread = 5 * time.Minute
	// ErrorRetry: a full round that ends in an error is due again after
	// ErrorRetry, doubling with each consecutive failure up to the interval
	// (5, 10, 20 ... min), and back to the interval on a success: a
	// persistently failing critic does not rerun 12 times an hour against a
	// shared budget bucket.
	ErrorRetry = 5 * time.Minute
)

const (
	DefaultMinHold    = 5 * time.Second
	DefaultQuickQuiet = 3
)

// Runner runs one round of the named critic. settle is called with what the
// round spent (it may be called more than once: once per plugin call). quiet
// reports a round that held an upstream long-poll open and heard nothing.
type Runner func(ctx context.Context, name string, settle func([]model.Spend)) (quiet bool, err error)

// Entry is one critic's place in the schedule, as the heartbeat shows it.
type Entry struct {
	Next    time.Time `json:"next"`
	Last    time.Time `json:"last,omitzero"`
	Running bool      `json:"running,omitempty"`
	// Hung: the round passed its deadline and has not returned; its slot
	// is back in the pool, the critic is not run again until it returns.
	Hung     bool               `json:"hung,omitempty"`
	Deferred string             `json:"deferred,omitempty"` // why the last reservation waited
	Err      string             `json:"err,omitempty"`
	Est      map[string]float64 `json:"est,omitempty"`
	Cred     string             `json:"cred,omitempty"`
	Class    budget.Class       `json:"class,omitempty"`
	// Wake are the entity keys a seat changed (wake.Watcher) and not yet
	// taken by a round, and WakeAt the earliest of their deadlines; a
	// write-only round takes only the keys due, and the cadence (Next) does
	// not move for it. The scheduler is the ONE place a wake's deadline
	// lives (review B1): the watcher only reports changes.
	Wake     []string  `json:"wake,omitempty"`
	WakeAt   time.Time `json:"wake_at,omitzero"`
	LastWake time.Time `json:"last_wake,omitzero"`
	interval time.Duration
	started  time.Time
	quick    int
	pend     map[string]time.Time // key -> deadline
	wrote    map[string]time.Time // key -> when a round last took it
	taken    []string             // the keys the running round took
	wakeOnly bool                 // the running round is write-only
	fails    int                  // consecutive failed full rounds (the error retry doubles with each)
}

// Scheduler runs the rounds. Fields are set before Run; zero values take
// the defaults.
type Scheduler struct {
	List   func(ctx context.Context) ([]*model.Critic, error)
	Run    Runner
	Ledger *budget.Ledger
	Now    func() time.Time
	// Jitter returns a duration in [0, d): the start spread (rand in
	// production, fixed in tests).
	Jitter       func(d time.Duration) time.Duration
	Pool         int
	RoundTimeout time.Duration
	ListEvery    time.Duration
	Out          io.Writer
	// Deadline gives a round its context (nil: RoundTimeout from now);
	// tests cancel it by hand instead of waiting on a clock.
	Deadline func(ctx context.Context) (context.Context, context.CancelFunc)
	// End ends a critic whose end is reached (reason), or retries the kills
	// of one already ended (reason ""); Warn sends the advance warning of an
	// expiry. nil: ends are not enforced (tests of the schedule alone).
	End  func(ctx context.Context, w *model.Critic, reason string) error
	Warn func(ctx context.Context, w *model.Critic, at time.Time) error
	// Follow is a with-role critic's role now (fleet.FollowRole): followed
	// along moved-to when absorbed, retired when gone; an error means
	// unknown, and nothing ends. Repoint moves every address of an absorbed
	// role on that critic to the absorbing role (fleet.Repoint, Only).
	Follow  func(ctx context.Context, id string) (current string, retired bool, why string, err error)
	Repoint func(ctx context.Context, w *model.Critic, from, to string) error
	// Watch is told every critic listing (wake.Watcher.Sync: the entity
	// forms it follows for write-on-change); it must not block (the follows
	// run off the tick). nil: no write-on-change.
	Watch func(ctx context.Context, ws []*model.Critic)
	// WakeDelay is how long after a seat's change its entity is written
	// (one burst rides one write), WakeGap the least time between two
	// writes of one entity (contract 5: written within 2 s, at most once per
	// entity per 5 s; the tick is 1 s). Zero: the defaults.
	WakeDelay, WakeGap time.Duration
	MinHold            time.Duration
	QuickQuiet         int

	mu       sync.Mutex
	entries  map[string]*Entry
	listed   time.Time
	slots    int // in use
	inflight sync.WaitGroup
}

func (s *Scheduler) defaults() {
	if s.Pool <= 0 {
		s.Pool = DefaultPool
	}
	if s.RoundTimeout <= 0 {
		s.RoundTimeout = DefaultRoundTimeout
	}
	if s.ListEvery <= 0 {
		s.ListEvery = DefaultListEvery
	}
	if s.Out == nil {
		s.Out = io.Discard
	}
	if s.Jitter == nil {
		s.Jitter = func(time.Duration) time.Duration { return 0 }
	}
	if s.entries == nil {
		s.entries = map[string]*Entry{}
	}
	if s.WakeDelay <= 0 {
		s.WakeDelay = DefaultWakeDelay
	}
	if s.WakeGap <= 0 {
		s.WakeGap = DefaultWakeGap
	}
	if s.MinHold <= 0 {
		s.MinHold = DefaultMinHold
	}
	if s.QuickQuiet <= 0 {
		s.QuickQuiet = DefaultQuickQuiet
	}
}

// Tick is one pass: re-list when due, then start every due critic a pool
// slot and its budget allow. It never blocks on a round.
func (s *Scheduler) Tick(ctx context.Context) {
	s.mu.Lock()
	s.defaults()
	now := s.Now()
	needList := s.listed.IsZero() || now.Sub(s.listed) >= s.ListEvery
	s.mu.Unlock()
	if needList {
		ws, err := s.List(ctx)
		if err != nil {
			fmt.Fprintf(s.Out, "ebacd: list critics: %v\n", err)
		} else {
			s.ends(ctx, ws, now)
			s.sync(ws, now)
			if s.Watch != nil {
				s.Watch(ctx, ws)
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range s.dueNames(now) {
		if s.slots >= s.Pool {
			return
		}
		e := s.entries[name]
		// A due cadence round is a full round: it writes every pending
		// change too, so it takes the wake keys with it. Otherwise only the
		// wake is due: a write-only round of the woken entities.
		cadence := !e.Next.After(now)
		est := e.Est
		if !cadence {
			est = wakeEst(e)
		}
		g, until, ok := s.Ledger.Reserve(e.Cred, e.Class, est)
		if !ok {
			if cadence {
				e.Next = until
			} else {
				e.deferWake(now, until)
			}
			e.Deferred = fmt.Sprintf("budget %s short at %s, retry %s", e.Cred, now.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339))
			fmt.Fprintf(s.Out, "%s: reserve %s %v (%s) deferred until %s\n", name, e.Cred, est, e.Class, until.UTC().Format(time.RFC3339))
			continue
		}
		rctx := ctx
		e.taken, e.wakeOnly = e.take(now, cadence), !cadence
		if !cadence {
			rctx = wake.With(ctx, e.taken)
			fmt.Fprintf(s.Out, "%s: write-only round for %s\n", name, strings.Join(e.taken, ","))
		}
		e.Deferred = ""
		e.Running = true
		e.started = now
		s.slots++
		s.inflight.Add(1)
		go s.round(rctx, name, g)
	}
}

// ends enforces every critic's end before it is scheduled: a critic whose end
// is reached is ended (and leaves the schedule), one ended earlier whose forms
// are not all gone has its kills retried, and an expiry inside the warning
// window is announced once. A critic whose round is running is left for the
// next listing.
func (s *Scheduler) ends(ctx context.Context, ws []*model.Critic, now time.Time) {
	if s.End == nil {
		return
	}
	for _, w := range ws {
		s.mu.Lock()
		running := s.entries[w.Name] != nil && s.entries[w.Name].Running
		s.mu.Unlock()
		if running {
			continue
		}
		switch {
		case w.Runtime.EndedAt != nil:
			if err := s.End(ctx, w, ""); err != nil {
				fmt.Fprintf(s.Out, "%s: %v\n", w.Name, err)
			}
		case w.Runtime.Archived:
			if at, due := w.PurgeDue(); due && !now.Before(at) {
				if err := s.End(ctx, w, "purge: archived "+w.Runtime.ArchivedAt.UTC().Format(time.RFC3339)); err != nil {
					fmt.Fprintf(s.Out, "%s: %v\n", w.Name, err)
				}
			}
		case w.Runtime.Stopped:
		case w.Stop.WithRole != "":
			if s.Follow == nil {
				continue
			}
			cur, retired, why, err := s.Follow(ctx, w.Stop.WithRole)
			switch {
			case err != nil:
				fmt.Fprintf(s.Out, "%s: with-role end not judged: %v\n", w.Name, err)
			case retired:
				if err := s.End(ctx, w, "role "+w.Stop.WithRole+" "+why); err != nil {
					fmt.Fprintf(s.Out, "%s: %v\n", w.Name, err)
				}
			case cur != w.Stop.WithRole:
				// Absorbed: the critic follows its role, it does not end.
				if s.Repoint == nil {
					continue
				}
				if err := s.Repoint(ctx, w, w.Stop.WithRole, cur); err != nil {
					fmt.Fprintf(s.Out, "%s: role %s absorbed into %s, repoint failed (retried next listing): %v\n", w.Name, w.Stop.WithRole, cur, err)
					continue
				}
				fmt.Fprintf(s.Out, "%s: role %s absorbed into %s: repointed, critic kept\n", w.Name, w.Stop.WithRole, cur)
				w.Stop.WithRole = cur
			}
		default:
			if reason := w.EndReason(now); reason != "" {
				if err := s.End(ctx, w, reason); err != nil {
					fmt.Fprintf(s.Out, "%s: %v\n", w.Name, err)
				}
				continue
			}
			if at, due := w.EndWarning(now); due && s.Warn != nil {
				if err := s.Warn(ctx, w, at); err != nil {
					fmt.Fprintf(s.Out, "%s: end warning: %v\n", w.Name, err)
				}
			}
		}
	}
}

// sync makes the entries the live critic set: new critics are due within the
// start spread, removed, stopped or archived ones leave, a changed interval
// or class takes effect at the next round.
func (s *Scheduler) sync(ws []*model.Critic, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listed = now
	seen := map[string]bool{}
	for _, w := range ws {
		if w.Runtime.Stopped || w.Runtime.Archived || w.NoAuthority {
			continue // a critic with no trusted authority is not run (#11)
		}
		seen[w.Name] = true
		e, ok := s.entries[w.Name]
		if !ok {
			e = &Entry{Next: firstDue(w, now, s.Jitter), Est: map[string]float64{}}
			s.entries[w.Name] = e
		}
		e.interval, e.Cred, e.Class = w.Interval(), Credential(w), ClassOf(w)
		for _, lim := range s.Ledger.LimitNames(e.Cred) {
			if _, ok := e.Est[lim]; !ok {
				e.Est[lim] = defaultEst
			}
		}
	}
	for name, e := range s.entries {
		if !seen[name] && !e.Running {
			delete(s.entries, name)
		}
	}
}

// firstDue is when a critic newly seen (at start, after a resume, or newly
// added) runs first: one interval after its last round if that is still ahead
// and that round succeeded, so a restart keeps its cadence; an OVERDUE critic
// (never polled, its interval passed while ebacd was down or it was stopped,
// or its last persisted round did not succeed: a round killed by ebacd's
// stop is retried, never skipped) at a jittered moment within
// min(interval, MaxOverdueSpread), so the overdue rounds spread out without
// waiting up to a whole interval.
func firstDue(w *model.Critic, now time.Time, jitter func(time.Duration) time.Duration) time.Time {
	rt := w.Runtime
	// A plugin that never records last_success (zero) is not judged failed.
	failed := !rt.LastSuccess.IsZero() && rt.LastSuccess.Before(rt.LastPolled)
	if next := rt.LastPolled.Add(w.Interval()); !rt.LastPolled.IsZero() && !failed && next.After(now) {
		return next
	}
	return now.Add(jitter(min(w.Interval(), MaxOverdueSpread)))
}

// dueNames is the critics due now and not running (a cadence round or a
// wake), most overdue first.
func (s *Scheduler) dueNames(now time.Time) []string {
	var out []string
	for name, e := range s.entries {
		if !e.Running && !e.dueAt().After(now) {
			out = append(out, name)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := s.entries[out[i]].dueAt(), s.entries[out[j]].dueAt()
		if !a.Equal(b) {
			return a.Before(b)
		}
		return out[i] < out[j]
	})
	return out
}

// dueAt is the earlier of the cadence round and a pending wake.
func (e *Entry) dueAt() time.Time {
	if !e.WakeAt.IsZero() && e.WakeAt.Before(e.Next) {
		return e.WakeAt
	}
	return e.Next
}

// Wake reports that a seat changed critic's entity key now. Its write is due
// WakeDelay later, and never sooner than WakeGap after a round last took the
// key; a key already pending keeps its deadline (the change rides that
// write, which reads the form when it runs). A key taken by a running round
// is pending again: the round may have read the form before this change.
// A critic unknown to the schedule is ignored.
func (s *Scheduler) Wake(critic, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaults()
	e := s.entries[critic]
	if e == nil {
		return
	}
	if e.pend == nil {
		e.pend, e.wrote = map[string]time.Time{}, map[string]time.Time{}
	}
	if _, ok := e.pend[key]; ok {
		return
	}
	now := s.Now()
	at := now.Add(s.WakeDelay)
	if g := e.wrote[key].Add(s.WakeGap); !e.wrote[key].IsZero() && g.After(at) {
		at = g
	}
	e.pend[key] = at
	e.mirror()
}

// WakeAt asks for a write-only round of key at a given time (a plugin's
// Reply.Rewake): an earlier pending wake of the key stands.
func (s *Scheduler) WakeAt(critic, key string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaults()
	e := s.entries[critic]
	if e == nil {
		return
	}
	if e.pend == nil {
		e.pend, e.wrote = map[string]time.Time{}, map[string]time.Time{}
	}
	if old, ok := e.pend[key]; ok && !old.After(at) {
		return
	}
	e.pend[key] = at
	e.mirror()
}

// take removes the keys a round starting now takes: every pending key for a
// cadence round (a full pass writes them all), only the due ones for a
// write-only round. Each taken key's last write is now.
func (e *Entry) take(now time.Time, cadence bool) []string {
	var out []string
	for k, at := range e.pend {
		if cadence || !at.After(now) {
			out = append(out, k)
			delete(e.pend, k)
			e.wrote[k] = now
		}
	}
	sort.Strings(out)
	e.mirror()
	return out
}

func (e *Entry) rearm(held, minHold time.Duration, quickMax int) bool {
	if held >= minHold {
		e.quick = 0
		return true
	}
	e.quick++
	return e.quick <= quickMax
}

// deferWake moves every due key to until (a budget deferral).
func (e *Entry) deferWake(now, until time.Time) {
	for k, at := range e.pend {
		if !at.After(now) {
			e.pend[k] = until
		}
	}
	e.mirror()
}

// mirror is Wake and WakeAt from pend (the heartbeat's view; dueAt).
func (e *Entry) mirror() {
	e.Wake, e.WakeAt = nil, time.Time{}
	for k, at := range e.pend {
		e.Wake = append(e.Wake, k)
		if e.WakeAt.IsZero() || at.Before(e.WakeAt) {
			e.WakeAt = at
		}
	}
	sort.Strings(e.Wake)
}

// wakeEst is a write-only round's reservation: one unit per limit (a
// fresh read before the write and the write itself), never the cadence
// round's estimate.
func wakeEst(e *Entry) map[string]float64 {
	out := map[string]float64{}
	for lim := range e.Est {
		out[lim] = defaultEst
	}
	return out
}

// round runs one critic's round under its deadline. Past the deadline the
// pool slot is released and the critic marked hung; it stays out of the
// schedule until the round returns.
func (s *Scheduler) round(ctx context.Context, name string, g budget.Grant) {
	defer s.inflight.Done()
	dl := s.Deadline
	if dl == nil {
		dl = func(c context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(c, s.RoundTimeout)
		}
	}
	rctx, cancel := dl(ctx)
	defer cancel()
	var spentMu sync.Mutex
	var spent []model.Spend
	type outcome struct {
		quiet bool
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		quiet, err := s.Run(rctx, name, func(sp []model.Spend) {
			spentMu.Lock()
			spent = append(spent, sp...)
			spentMu.Unlock()
		})
		done <- outcome{quiet, err}
	}()
	var out outcome
	select {
	case out = <-done:
	case <-rctx.Done():
		if ctx.Err() != nil {
			// ebacd is stopping, not a hung round: wait for it like any other.
			out = <-done
			s.finish(name, g, spent, &spentMu, out.quiet, out.err, true)
			return
		}
		s.mu.Lock()
		if e := s.entries[name]; e != nil {
			e.Hung = true
		}
		s.slots--
		s.mu.Unlock()
		fmt.Fprintf(s.Out, "%s: round passed its %s deadline: killed, pool slot released\n", name, s.RoundTimeout)
		out = <-done // the runner's own context is cancelled: wait for it to return
		s.finish(name, g, spent, &spentMu, false, fmt.Errorf("deadline %s: %v", s.RoundTimeout, out.err), false)
		return
	}
	s.finish(name, g, spent, &spentMu, out.quiet, out.err, true)
}

func (s *Scheduler) finish(name string, g budget.Grant, spent []model.Spend, mu *sync.Mutex, quiet bool, err error, releaseSlot bool) {
	mu.Lock()
	sp := append([]model.Spend(nil), spent...)
	mu.Unlock()
	s.Ledger.Settle(g, sp)
	s.mu.Lock()
	defer s.mu.Unlock()
	if releaseSlot {
		s.slots--
	}
	e := s.entries[name]
	if e == nil {
		return
	}
	now := s.Now()
	taken, wakeOnly := e.taken, e.wakeOnly
	e.Running, e.Hung, e.taken, e.wakeOnly = false, false, nil, false
	e.Err = ""
	if err != nil && len(taken) > 0 {
		// A failed round, write-only or full, puts back the seat changes it
		// took, due a gap later, not a cadence interval later (review N1, r2).
		for _, k := range taken {
			if at, ok := e.pend[k]; !ok || at.After(now.Add(s.WakeGap)) {
				e.pend[k] = now.Add(s.WakeGap)
			}
		}
		e.mirror()
	}
	if wakeOnly {
		// A write-only round leaves the cadence and the estimate alone.
		e.LastWake = now
		if err != nil {
			e.Err = model.FirstLine(err.Error())
			fmt.Fprintf(s.Out, "%s: write-only round: %v (retried in %s)\n", name, err, s.WakeGap)
		}
		return
	}
	e.Last = now
	e.Next = now.Add(e.interval)
	if err == nil {
		e.fails = 0
		if quiet && e.rearm(now.Sub(e.started), s.MinHold, s.QuickQuiet) {
			e.Next = now
		}
	} else {
		// A failed full round is retried soon, not a whole interval later;
		// the wait doubles with each consecutive failure, up to the interval.
		e.fails++
		e.Next = now.Add(errorRetry(e.fails, e.interval))
		e.Err = model.FirstLine(err.Error())
		fmt.Fprintf(s.Out, "%s: %v (retry at %s)\n", name, err, e.Next.UTC().Format(time.RFC3339))
	}
	// The next estimate is this round's spend, smoothed: half the last
	// estimate, half what was spent (never below the default).
	got := map[string]float64{}
	for _, x := range sp {
		got[x.Limit] += x.N
	}
	for _, lim := range s.Ledger.LimitNames(e.Cred) {
		prev, ok := e.Est[lim]
		if !ok {
			prev = defaultEst
		}
		e.Est[lim] = max(defaultEst, (prev+got[lim])/2)
	}
}

// errorRetry is the wait after the n-th consecutive failed full round:
// ErrorRetry doubled n-1 times, never more than the interval.
func errorRetry(n int, interval time.Duration) time.Duration {
	d := ErrorRetry
	for i := 1; i < n && d < interval; i++ {
		d *= 2
	}
	return min(d, interval)
}

// Snapshot is every entry, for the heartbeat.
func (s *Scheduler) Snapshot() map[string]Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Entry{}
	for n, e := range s.entries {
		c := *e
		c.Est = map[string]float64{}
		for k, v := range e.Est {
			c.Est[k] = v
		}
		out[n] = c
	}
	return out
}

// Wait blocks until every started round has returned.
func (s *Scheduler) Wait() { s.inflight.Wait() }

// Credential is the one place that knows which upstream credential a critic
// spends: the budget is per credential because the upstream's quota is per
// account. "" is unmetered.
func Credential(w *model.Critic) string {
	switch w.SourceName() {
	case model.SourceReleases, model.SourceRoster, model.SourceKeelBranches, "keel-threads":
		return "" // public github.com, figaro, keel: no shared account quota
	case "teams-chat", model.SourceTeamsLive:
		return "teams"
	}
	host := w.Host
	if host == "" {
		host = "github.com"
	}
	if w.Anonymous() {
		return "anonymous:" + host
	}
	return "github:" + host
}

// ClassOf is a critic's priority class: its own priority if set, else by
// what it serves (a waiting seat or asker first, scans next, backfill last).
func ClassOf(w *model.Critic) budget.Class {
	if w.Priority != "" {
		return budget.Class(w.Priority)
	}
	switch w.SourceName() {
	case model.SourceApprove, model.SourceOrgApprove, "teams-chat", "keel-threads":
		return budget.WakeCritical
	case model.SourceScout:
		return budget.Scan
	case model.SourceBandHub, model.SourceRoster, model.SourceReleases, model.SourceKeelBranches, "github-author":
		return budget.Backfill
	}
	if w.Mode == model.ModeReviewer {
		return budget.WakeCritical
	}
	return budget.Scan
}
