package ghcache

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// #165 (August auto-requeue), the sync's side. Literal oracle: the entry key of askID ("000000000001") is
// queue.burrow-walnut (computed outside ebac with sha256sum; sdk/model/queuewrite165_test.go).
const (
	q165Form = "@0000000000000000000000000000e663"
	q165Key  = "queue.burrow-walnut"
)

func q165Ask() map[string]json.RawMessage {
	return ask(map[string]any{"queue": q165Form, "k": 1, "n": 2, "parent": 900, "why": "w", "approach": "a", "files": []string{"f"}, "needs": []string{"none"},
		"verify": []string{"go test ./x"}, "mutation": "m", "must_not_break": []string{"b"}, "size": "s", "risks": []string{"r"}})
}

// createdRounds records the ask (round 1) and creates it (round 2): the creator of round 2.
func createdRounds(t *testing.T, gh *createGH, st *State, asks map[string]json.RawMessage, t0 time.Time) *creator {
	t.Helper()
	createRound(t, gh, st, asks, t0, nil)
	c, _ := createRound(t, gh, st, asks, t0.Add(time.Minute), nil)
	if st.Creates[askID] == nil || st.Creates[askID].State != "created" {
		t.Fatalf("not created: %+v register %v", st.Creates[askID], c.reg)
	}
	return c
}

// An ask naming a queue: the round its issue is created writes ONE posted work entry on that queue under the
// praxis id's key, carrying the issue, its praxis id, title, Delivers as the acceptance and the asker as owner.
// An ask naming none writes no queue entry. RED today: no queue write at all.
func TestACreatedIssueWritesItsWorkEntryOnItsQueue(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	gh, st := &createGH{}, &State{}
	c := createdRounds(t, gh, st, q165Ask(), t0)
	if len(c.queued) != 1 {
		t.Fatalf("queue writes %d, want 1: %+v", len(c.queued), c.queued)
	}
	fw := c.queued[0]
	if fw.Queue != q165Form || fw.Key != "" || fw.Inputs || len(fw.Set) != 1 || fw.Set[q165Key] == nil {
		t.Fatalf("the queue write: %+v", fw)
	}
	var e map[string]any
	if err := json.Unmarshal(fw.Set[q165Key], &e); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"kind": "work", "state": "posted", "praxis_id": askID, "issue": float64(1001), "repo": "example/repo",
		"owner": "@00000001", "requested_by": "gh-cache for @00000001 (praxis create)", "acceptance": "A checkable result", "parent": "example/repo#900",
		"priority": float64(5), "by": "sync", "source": "gh-cache praxis create of example/repo#900: example/repo#1001 (praxis id 000000000001)", "state_at": "2026-12-04T23:01:00Z"}
	for k, v := range want {
		if e[k] != v {
			t.Errorf("entry %s = %v, want %v", k, e[k], v)
		}
	}
	if e["title"] == "" || e["title"] == nil {
		t.Errorf("entry has no title: %v", e)
	}
	// Control: no queue named, no queue write.
	gh2, st2 := &createGH{}, &State{}
	asks := q165Ask()
	var m map[string]any
	_ = json.Unmarshal(asks[askID], &m)
	delete(m, "queue")
	asks[askID] = mustJSON(m)
	if c2 := createdRounds(t, gh2, st2, asks, t0); len(c2.queued) != 0 {
		t.Fatalf("no queue named, yet %d queue write(s)", len(c2.queued))
	}
}

// After the created round the core's answer decides: landed or exists ends it (no write, no alarm, ever again);
// no answer (the write never reached the core) or a store error writes it again (the error alarmed); a refusal
// alarms sync.alarm.queue.<id> with the reason every round the record stays, and never writes again. RED if an
// answered entry is written again, an unanswered one is dropped, or a refusal is silent.
func TestTheCoresAnswerEndsRetriesOrAlarmsTheWorkEntry(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	next := func(st *State, gh *createGH, results map[string]string, at time.Time) *creator {
		p := Pass{Reviewers: testRV, Now: at, Auth: scopeAuth("example/repo"), Ours: "ours", Children: map[string]string{"repo-issue-1001": "@000000f1"}, QueueResults: results}
		sy := &syncer{ctx: context.Background(), gh: gh, p: p, now: at, logf: func(string, ...any) {}, children: p.Children}
		c := &creator{s: sy, st: st, p: p, reg: map[string]any{}}
		c.issues(q165Ask())
		return c
	}
	alarm := func(c *creator) map[string]any {
		al, _ := c.reg["alarm"].(map[string]any)
		q, _ := al[AlarmQueue].(map[string]any)
		m, _ := q[askID].(map[string]any)
		return m
	}
	for _, tc := range []struct {
		name    string
		results map[string]string
		writes  int
		alarm   string // the alarm's why or error ("" none)
		state   string
	}{
		{"landed", map[string]string{askID: model.QueueLanded}, 0, "", "done"},
		{"exists (a replay)", map[string]string{askID: model.QueueExists}, 0, "", "done"},
		{"no answer", nil, 1, "", ""},
		{"store error", map[string]string{askID: model.QueueError + "no such form"}, 1, "no such form", ""},
		{"refused: no grant", map[string]string{askID: model.QueueRefused + model.QueueNoGrant}, 0, model.QueueNoGrant, "refused"},
		{"refused: collision", map[string]string{askID: model.QueueRefused + model.QueueCollision}, 0, model.QueueCollision, "refused"},
	} {
		gh, st := &createGH{}, &State{}
		createdRounds(t, gh, st, q165Ask(), t0)
		c := next(st, gh, tc.results, t0.Add(2*time.Minute))
		a := alarm(c)
		got := ""
		if a != nil {
			got, _ = a["why"].(string)
			if got == "" {
				got, _ = a["error"].(string)
			}
		}
		if len(c.queued) != tc.writes || got != tc.alarm || st.Creates[askID].QState != tc.state {
			t.Errorf("%s: writes %d alarm %v state %q; want %d %q %q", tc.name, len(c.queued), a, st.Creates[askID].QState, tc.writes, tc.alarm, tc.state)
		}
		// The round after: an answered or refused entry is never written again; a refusal alarms again.
		c = next(st, gh, nil, t0.Add(3*time.Minute))
		wantAgain := 0
		if tc.state == "" {
			wantAgain = 1
		}
		if len(c.queued) != wantAgain || (tc.state == "refused") != (alarm(c) != nil) {
			t.Errorf("%s, next round: writes %d alarm %v", tc.name, len(c.queued), alarm(c))
		}
	}
}

// Through Run: the queue write goes out after every child write (so a child write that does not land stops it)
// and is never counted among the child writes (State.Wrote), whose redo logic it must not shift. RED if Run drops
// the queue write or lists it as a child write.
func TestRunSendsTheQueueWriteLastAndOutsideWrote(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	gh := &createGH{now: t0}
	pass := func(at time.Time) Pass {
		return Pass{Reviewers: testRV, Config: &Config{Repos: []string{"example/repo"}}, Now: at, Auth: scopeAuth("example/repo"), Ours: "ours",
			Children: map[string]string{}, PraxisNew: q165Ask()}
	}
	r1, err := Run(context.Background(), gh, State{}, pass(t0))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := Run(context.Background(), gh, r1.State, pass(t0.Add(time.Minute)))
	if err != nil || len(r2.Forms) < 2 {
		t.Fatalf("round 2: %v, %d writes", err, len(r2.Forms))
	}
	last := r2.Forms[len(r2.Forms)-1]
	if last.Queue != q165Form || last.Set[q165Key] == nil {
		t.Fatalf("last write %+v, want the queue write", last)
	}
	for _, f := range r2.Forms[:len(r2.Forms)-1] {
		if f.Queue != "" {
			t.Fatalf("a queue write before a child write: %+v", r2.Forms)
		}
	}
	if len(r2.State.Wrote) != len(r2.Forms)-1 {
		t.Fatalf("State.Wrote %v counts the queue write (%d forms)", r2.State.Wrote, len(r2.Forms))
	}
}

// The round's Pass carries the core's queue answers from the critic the core sent (runtime.queue_results), beside
// what landed and the held children. RED if Handle stops passing them (every answered entry would be written again).
func TestTheRoundTakesTheCoresQueueAnswersFromTheCritic(t *testing.T) {
	w := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache, Reviewers: testRV}
	w.Runtime.QueueResults = map[string]string{askID: model.QueueLanded}
	w.Runtime.FormsLanded = 3
	w.Runtime.Children = map[string]string{"repo-issue-1001": "@000000f1"}
	p := passOf(w, plugin.Request{}, &Config{Repos: []string{"example/repo"}}, time.Hour, time.Unix(0, 0))
	if p.QueueResults[askID] != model.QueueLanded || len(p.QueueResults) != 1 || p.Landed != 3 || p.Children["repo-issue-1001"] != "@000000f1" {
		t.Fatalf("pass: queue %v landed %d children %v", p.QueueResults, p.Landed, p.Children)
	}
}

// The entry the sync writes carries only model.QueueEntryFields, each of its declared type, and stays under the
// core's bound even when the title and Delivers are long (each cut to QueueTextMax bytes). RED if the sync writes a
// field the core refuses, or an entry the core would refuse too-big.
func TestTheWorkEntryFitsTheCoresWhitelistAndBound(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	asks := q165Ask()
	var m map[string]any
	_ = json.Unmarshal(asks[askID], &m)
	m["delivers"] = strings.Repeat("é", 3000) // multi-byte: the cut lands on a rune boundary
	m["summary"] = strings.Repeat("s", 3000)
	asks[askID] = mustJSON(m)
	c := createdRounds(t, &createGH{}, &State{}, asks, t0)
	if len(c.queued) != 1 {
		t.Fatalf("queue writes %d", len(c.queued))
	}
	raw := c.queued[0].Set[q165Key]
	if len(raw) > model.QueueEntryMax {
		t.Fatalf("entry of %d bytes, over the core's %d", len(raw), model.QueueEntryMax)
	}
	var e map[string]json.RawMessage
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	for k, v := range e {
		typ, ok := model.QueueEntryFields[k]
		if !ok {
			t.Errorf("field %s is not one the core takes", k)
			continue
		}
		isString := len(v) > 0 && v[0] == '"'
		if (typ == "string") != isString {
			t.Errorf("field %s = %s, want a %s", k, v, typ)
		}
	}
	var acc string
	_ = json.Unmarshal(e["acceptance"], &acc)
	if len(acc) > QueueTextMax || !utf8.ValidString(acc) || acc == "" {
		t.Errorf("acceptance of %d bytes (valid UTF-8 %v)", len(acc), utf8.ValidString(acc))
	}
}

// An ask whose id is no praxis id (12 hex) gets no work entry: the core could never answer it under that id, so
// the sync alarms bad-id at once and writes nothing (review r1 W3: before, it was sent again every round, silently).
// RED if the sync writes it.
func TestAnAskWithANonHexIDGetsAnAlarmNotAnEntry(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	const bad = "not-a-praxis"
	asks := map[string]json.RawMessage{bad: q165Ask()[askID]}
	gh, st := &createGH{}, &State{}
	createRound(t, gh, st, asks, t0, nil)
	c, _ := createRound(t, gh, st, asks, t0.Add(time.Minute), nil)
	if st.Creates[bad] == nil || st.Creates[bad].State != "created" {
		t.Fatalf("not created: %+v", st.Creates[bad])
	}
	al, _ := c.reg["alarm"].(map[string]any)
	q, _ := al[AlarmQueue].(map[string]any)
	a, _ := q[bad].(map[string]any)
	if len(c.queued) != 0 || a == nil || a["why"] != QueueBadID {
		t.Fatalf("writes %d, alarm %v", len(c.queued), a)
	}
}

// #165b: source and requested_by name the cache and the verb that caused the entry (the ask's trigger: split or
// new; none: create), and the issue form never keeps the trigger. RED if the entry stops naming them, or the trigger
// lands on the form.
func TestTheWorkEntryNamesTheCacheAndItsTrigger(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ trigger, src, by string }{
		{"split", "gh-cache praxis split of example/repo#900: example/repo#1001 (praxis id 000000000001)", "gh-cache for @00000001 (praxis split)"},
		{"new", "gh-cache praxis new of example/repo#900: example/repo#1001 (praxis id 000000000001)", "gh-cache for @00000001 (praxis new)"},
		{"bogus", "gh-cache praxis create of example/repo#900: example/repo#1001 (praxis id 000000000001)", "gh-cache for @00000001 (praxis create)"},
	} {
		asks := q165Ask()
		var m map[string]any
		_ = json.Unmarshal(asks[askID], &m)
		m["trigger"] = tc.trigger
		asks[askID] = mustJSON(m)
		st := &State{}
		c := createdRounds(t, &createGH{}, st, asks, t0)
		var e map[string]any
		_ = json.Unmarshal(c.queued[0].Set[q165Key], &e)
		if e["source"] != tc.src || e["requested_by"] != tc.by {
			t.Errorf("%s: source %q requested_by %q", tc.trigger, e["source"], e["requested_by"])
		}
		var px map[string]any
		_ = json.Unmarshal(c.mint(st.Creates[askID]).Set["praxis"], &px)
		if _, kept := px["trigger"]; kept || px["summary"] == nil {
			t.Errorf("%s: the minted praxis keeps the trigger: %v", tc.trigger, px)
		}
	}
}

// An entry the core skipped past the day's cap alarms with the cap named and is never sent again. RED if the
// over-day refusal is written again or alarms without saying why.
func TestAnOverDayEntryAlarmsOnceRefusedNeverAgain(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC)
	gh, st := &createGH{}, &State{}
	createdRounds(t, gh, st, q165Ask(), t0)
	p := Pass{Reviewers: testRV, Now: t0.Add(2 * time.Minute), Auth: scopeAuth("example/repo"), Ours: "ours", Critic: "gh-cache",
		Children: map[string]string{"repo-issue-1001": "@000000f1"}, QueueResults: map[string]string{askID: model.QueueRefused + model.QueueOverDay}}
	sy := &syncer{ctx: context.Background(), gh: gh, p: p, now: p.Now, logf: func(string, ...any) {}, children: p.Children}
	c := &creator{s: sy, st: st, p: p, reg: map[string]any{}}
	c.issues(q165Ask())
	al, _ := c.reg["alarm"].(map[string]any)
	q, _ := al[AlarmQueue].(map[string]any)
	a, _ := q[askID].(map[string]any)
	detail, _ := a["detail"].(string)
	if len(c.queued) != 0 || a["why"] != model.QueueOverDay || !strings.Contains(detail, "cap of 10 entries a day") || !strings.Contains(detail, "at most one note a day, which may not name this entry") || strings.Contains(detail, "was told") { // review r1 B1: never claims a delivery
		t.Fatalf("writes %d alarm %v", len(c.queued), a)
	}
}
