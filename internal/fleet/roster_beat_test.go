package fleet

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/sched"
)

// BeatOf is the census's one form of kind ebac.daemon; no such form is
// (nil, nil), never an error (the roster then says ebacd is not running).
func TestBeatOfIsTheCensusHeartbeatForm(t *testing.T) {
	beat := &form.CriticForm{ID: "@b", Keys: map[string]json.RawMessage{
		"kind": json.RawMessage(`"ebac.daemon"`), "beat": json.RawMessage(`{"at":"2026-12-01T20:00:00Z","every_s":60}`)}}
	other := &form.CriticForm{ID: "@q", Keys: map[string]json.RawMessage{"kind": json.RawMessage(`"ebac.queue"`)}}
	b, err := BeatOf(&form.Census{Forms: []*form.CriticForm{other, beat}})
	if err != nil || b == nil || !b.At.Equal(time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)) || b.EveryS != 60 {
		t.Fatalf("beat %+v %v; want at 2026-12-01T20:00:00Z every 60 s", b, err)
	}
	if b, err := BeatOf(&form.Census{Forms: []*form.CriticForm{other}}); b != nil || err != nil {
		t.Fatalf("no heartbeat form: %+v %v; want nil, nil", b, err)
	}
}

// ebac show's next-due line is the critic's live entry in ebacd's schedule: the next round, DUE when past,
// running, a pending wake, the last error, or no entry at all. RED if show cannot say when a critic runs next.
func TestNextDueIsTheSchedulersEntry(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		e    *sched.Entry
		want string
	}{
		{&sched.Entry{Next: now.Add(4 * time.Minute)}, "2026-12-09T04:34:00Z (in 4m0s)"},
		{&sched.Entry{Next: now.Add(-2 * time.Minute)}, "DUE since 2026-12-09T04:28:00Z (2m0s ago)"},
		{&sched.Entry{Next: now.Add(time.Hour), Running: true}, "round running"},
		{&sched.Entry{Next: now.Add(5 * time.Minute), Err: "boom"}, "2026-12-09T04:35:00Z (in 5m0s); last round error: boom"},
		{nil, "not in ebacd's schedule"},
	} {
		if got := NextDue(c.e, now); !strings.HasPrefix(got, c.want) {
			t.Errorf("%+v: %q, want prefix %q", c.e, got, c.want)
		}
	}
}

// ebacd's endpoint answers a critic's form WITH its live schedule entry, so ebac show prints the next due without
// listing figaro or reading a second form (#156). RED if the form op drops the entry.
func TestTheEndpointAnswersTheFormWithTheLiveEntry(t *testing.T) {
	next := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	r := &RosterServer{Entries: func() map[string]sched.Entry { return map[string]sched.Entry{"cache": {Next: next}} }}
	r.Set(nil, RosterSummary{}, map[string]string{"cache": "@f", "other": "@g"}, next.Add(-time.Minute))
	rep := r.answer(rosterReq{Op: "form", Critic: "cache"})
	if rep.Form != "@f" || rep.Entry == nil || !rep.Entry.Next.Equal(next) {
		t.Fatalf("form op for cache: %+v", rep)
	}
	if rep := r.answer(rosterReq{Op: "form", Critic: "other"}); rep.Form != "@g" || rep.Entry != nil {
		t.Fatalf("an unscheduled critic got an entry: %+v", rep)
	}
}
