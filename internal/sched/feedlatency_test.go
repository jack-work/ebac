package sched

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

type feedScale struct {
	wait, every, hold, tick time.Duration
	samples                 int
}

func scaleFromEnv() feedScale {
	if os.Getenv("EBAC_FEED_SCALE") == "real" {
		return feedScale{30 * time.Second, 45 * time.Second, DefaultMinHold, time.Second, 8}
	}
	return feedScale{150 * time.Millisecond, 225 * time.Millisecond, 25 * time.Millisecond, 5 * time.Millisecond, 8}
}

type fakeFeed struct {
	mu        sync.Mutex
	seqs      []int64
	published map[int64]time.Time
	detected  map[int64]time.Time
	starts    []time.Time
	quiet     int
	instant   bool
	wake      chan struct{}
}

func newFakeFeed() *fakeFeed {
	return &fakeFeed{published: map[int64]time.Time{}, detected: map[int64]time.Time{}, wake: make(chan struct{})}
}

func (f *fakeFeed) publish() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	seq := int64(len(f.seqs) + 1)
	f.seqs = append(f.seqs, seq)
	f.published[seq] = time.Now()
	close(f.wake)
	f.wake = make(chan struct{})
	return seq
}

func (f *fakeFeed) since(after int64) ([]int64, int64) {
	out, next := []int64{}, after
	for _, s := range f.seqs {
		if s > after {
			out, next = append(out, s), s
		}
	}
	return out, next
}

func (f *fakeFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	wait, _ := time.ParseDuration(r.URL.Query().Get("wait"))
	f.mu.Lock()
	f.starts = append(f.starts, time.Now())
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		evs, next := f.since(after)
		if len(evs) > 0 || f.instant || wait == 0 {
			f.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"events": evs, "next": next})
			return
		}
		ch := f.wake
		f.mu.Unlock()
		select {
		case <-ch:
		case <-deadline.C:
			f.mu.Lock()
			evs, next := f.since(after)
			f.mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{"events": evs, "next": next})
			return
		case <-r.Context().Done():
			return
		}
		f.mu.Lock()
	}
}

func (f *fakeFeed) counts() (starts, quiet int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts), f.quiet
}

func (f *fakeFeed) runner(srv *httptest.Server, wait time.Duration, rearm bool) Runner {
	var cursor int64
	return func(ctx context.Context, name string, settle func([]model.Spend)) (bool, error) {
		req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/events?after=%d&wait=%s", srv.URL, cursor, wait), nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		var page struct {
			Events []int64 `json:"events"`
			Next   int64   `json:"next"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
			return false, err
		}
		now := time.Now()
		f.mu.Lock()
		defer f.mu.Unlock()
		cursor = page.Next
		for _, s := range page.Events {
			f.detected[s] = now
		}
		if len(page.Events) == 0 {
			f.quiet++
		}
		return rearm && len(page.Events) == 0, nil
	}
}

func startFeedScheduler(t *testing.T, sc feedScale, f *fakeFeed, rearm bool) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := newClock()
	s := sched(c, ledger(t, c), newFake(), &model.Critic{Name: "feed", Source: "keel-threads", EverySec: 45})
	s.Now = time.Now
	s.Jitter = func(time.Duration) time.Duration { return 0 }
	s.ListEvery = time.Hour
	s.MinHold = sc.hold
	s.Run = f.runner(srv, sc.wait, rearm)
	ctx, cancel := context.WithCancel(context.Background())
	s.Tick(ctx)
	s.mu.Lock()
	e := s.entries["feed"]
	e.interval, e.Next = sc.every, time.Now()
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for tk := time.NewTicker(sc.tick); ; {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				s.Tick(ctx)
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done; s.Wait() })
}

func eventually(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

type latencies []time.Duration

func (l latencies) stats() (mean, p90, max time.Duration) {
	s := append(latencies(nil), l...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var sum time.Duration
	for _, d := range s {
		sum += d
	}
	return sum / time.Duration(len(s)), s[(len(s)*9)/10], s[len(s)-1]
}

func measureDetection(t *testing.T, sc feedScale, rearm bool) (latencies, int) {
	f := newFakeFeed()
	startFeedScheduler(t, sc, f, rearm)
	patience := 6 * (sc.wait + sc.every)
	var out latencies
	for i := 0; i < sc.samples; i++ {
		_, q0 := f.counts()
		eventually(t, "two quiet polls", patience, func() bool { _, q := f.counts(); return q >= q0+2 })
		n0, _ := f.counts()
		eventually(t, "the next poll to start", patience, func() bool { n, _ := f.counts(); return n > n0 })
		f.mu.Lock()
		n := len(f.starts)
		start, cycle := f.starts[n-1], f.starts[n-1].Sub(f.starts[n-2])
		f.mu.Unlock()
		at := start.Add(time.Duration(float64(cycle) * float64(i) / float64(sc.samples)))
		time.Sleep(time.Until(at))
		seq := f.publish()
		eventually(t, fmt.Sprintf("event %d to be detected", seq), patience, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			_, ok := f.detected[seq]
			return ok
		})
		f.mu.Lock()
		out = append(out, f.detected[seq].Sub(f.published[seq]))
		f.mu.Unlock()
	}
	polls, _ := f.counts()
	return out, polls
}

func TestDetectionLatencyOfAKeelFeedCommentBeforeAndAfterTheRearm(t *testing.T) {
	sc := scaleFromEnv()
	before, beforePolls := measureDetection(t, sc, false)
	after, afterPolls := measureDetection(t, sc, true)
	bm, b90, bmax := before.stats()
	am, a90, amax := after.stats()
	t.Logf("wait %s every %s tick %s, %d comments at evenly spread phases of the steady cycle", sc.wait, sc.every, sc.tick, sc.samples)
	t.Logf("before (spacing only): mean %s p90 %s max %s, %d polls", bm.Round(time.Millisecond), b90.Round(time.Millisecond), bmax.Round(time.Millisecond), beforePolls)
	t.Logf("after (re-arm):        mean %s p90 %s max %s, %d polls", am.Round(time.Millisecond), a90.Round(time.Millisecond), amax.Round(time.Millisecond), afterPolls)
	if amax >= sc.every {
		t.Errorf("after the re-arm a comment waited %s, the old spacing is %s", amax, sc.every)
	}
	if bmax < sc.every/2 {
		t.Errorf("the baseline never waited in the spacing (max %s): the harness is not measuring it", bmax)
	}
	if am*4 > bm {
		t.Errorf("mean %s after against %s before: less than a 4x gain", am, bm)
	}
}

func TestAServerThatReturnsAtOnceWithNothingIsNotSpun(t *testing.T) {
	sc := scaleFromEnv()
	sc = feedScale{wait: sc.wait, every: 100 * time.Millisecond, hold: 50 * time.Millisecond, tick: 5 * time.Millisecond}
	f := newFakeFeed()
	f.instant = true
	startFeedScheduler(t, sc, f, true)
	window := 10 * sc.every
	time.Sleep(window)
	polls, _ := f.counts()
	if max := DefaultQuickQuiet + 1 + int(window/sc.every) + 1; polls > max {
		t.Fatalf("%d polls in %s against a server that never holds: want at most %d", polls, window, max)
	}
	if polls < DefaultQuickQuiet+1 {
		t.Fatalf("%d polls: the re-arm never ran", polls)
	}
}

func TestTheRearmComesBackWhenTheServerHoldsAgain(t *testing.T) {
	sc := feedScale{wait: 100 * time.Millisecond, every: 150 * time.Millisecond, hold: 50 * time.Millisecond, tick: 5 * time.Millisecond}
	f := newFakeFeed()
	f.instant = true
	startFeedScheduler(t, sc, f, true)
	eventually(t, "the guard to trip", 5*time.Second, func() bool { n, _ := f.counts(); return n > DefaultQuickQuiet+1 })
	f.mu.Lock()
	f.instant = false
	f.mu.Unlock()
	n0, _ := f.counts()
	eventually(t, "six polls once the server holds", 5*time.Second, func() bool { n, _ := f.counts(); return n >= n0+6 })
	f.mu.Lock()
	defer f.mu.Unlock()
	last, prev := f.starts[len(f.starts)-1], f.starts[len(f.starts)-2]
	if gap := last.Sub(prev); gap > sc.wait+4*sc.tick+20*time.Millisecond {
		t.Fatalf("gap between held polls %s, want about the wait %s", gap, sc.wait)
	}
}
