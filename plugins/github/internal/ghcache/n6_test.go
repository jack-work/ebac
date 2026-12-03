package ghcache

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

// #71gg D2 N6 (review-71ggd2-combined.md N6, strategist p6 12-03): an ENDED
// form with a write to GitHub in flight is never retired at the cap. The
// world: a cap full of held forms, the ended ones held longest, and one
// waiting create; the cap retires the longest-ended form (#100) for it. Each
// case puts one thing on #100: in flight, #100 stays and the next ended form
// (#101) goes; settled, #100 goes as before. (A push not landed is not a
// row: the round resolves every Pend before the cap, an unlanded one into a
// redo, which is the redo row.) Every case runs in a full round
// and in a write-only round (eviction needs no read). RED on fc60e491 for the
// in-flight cases: #100 was retired and its write dropped with it.
type n6Case struct {
	description string
	setup       func(w *capWorld, k string, now time.Time)
	kept        bool // #100 stays at the cap (#101 goes instead)
}

var n6Cases = []n6Case{
	{"nothing in flight: the longest-ended form retires", func(*capWorld, string, time.Time) {}, false},
	{"a comment create recorded, not yet posted, its ask on the form: kept", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "creating", At: now.Add(-time.Hour), Ask: askHash("hi"), Body: "m\nhi"}}
	}, true},
	{"a comment create recorded 24 h and 1 s ago (past CreatedTTL), its ask on the form: it no longer holds the slot", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "creating", At: now.Add(-24*time.Hour - time.Second), Ask: askHash("hi"), Body: "m\nhi"}}
	}, false},
	{"a comment create recorded exactly 24 h ago (at CreatedTTL), its ask on the form: kept", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "creating", At: now.Add(-24 * time.Hour), Ask: askHash("hi"), Body: "m\nhi"}}
	}, true},
	{"a comment asked on its form, not yet recorded: kept", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
	}, true},
	{"a comment asked with a unicode body, not yet recorded: kept", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"é ✓ a]b[c"}}}}`)
	}, true},
	{"a comment asked, refused as asked: settled, retires", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "refused", At: now.Add(-time.Hour), Ask: askHash("hi"), Why: "w"}}
	}, false},
	{"a comment asked, changed since its refusal: judged again, kept", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi again"}}}}`)
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "refused", At: now.Add(-time.Hour), Ask: askHash("hi"), Why: "w"}}
	}, true},
	{"a comment asked, created as asked (the write that clears the ask not yet landed): settled, retires", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":{"new":{"x":{"body":"hi"}}}}`)
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "created", At: now.Add(-time.Hour), Ask: askHash("hi"), ID: "c1"}}
	}, false},
	{"a comment created, the ask gone from the form: settled, retires", func(w *capWorld, k string, now time.Time) {
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "created", At: now.Add(-time.Hour), Ask: askHash("hi"), ID: "c1"}}
	}, false},
	{"a comment create recorded, its ask removed by the seat: never posted, retires", func(w *capWorld, k string, now time.Time) {
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "creating", At: now.Add(-time.Hour), Ask: askHash("hi"), Body: "m\nhi"}}
	}, false},
	{"its form not read this round (a transient read failure): what it asks is not known, kept", func(w *capWorld, k string, now time.Time) {
		w.unread[k] = true
	}, true},
	{"a redo open: kept", func(w *capWorld, k string, now time.Time) { w.st.Entities[k].Redo = true }, true},
	{"an unparseable want, nothing recorded: no ask can be read, so none posted, retires", func(w *capWorld, k string, now time.Time) {
		w.owned[k]["want"] = json.RawMessage(`{"comments":`)
	}, false},
}

func TestN6AnEndedFormWithAWriteInFlightIsNeverRetiredAtTheCap(t *testing.T) {
	now := time.Date(2026, 12, 3, 21, 0, 0, 0, time.UTC)
	for _, c := range n6Cases {
		for _, wake := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/write-only=%v", c.description, wake), func(t *testing.T) {
				w := newCapWorld(t, capCase{live: seq(1, 3), ended: seq(100, 3), creates: 1, max: 6,
					ttl: 6 * time.Hour, endedAt: now.Add(-time.Hour)}, now)
				w.owned, w.unread = map[string]map[string]json.RawMessage{}, map[string]bool{}
				for k := range w.kids {
					w.owned[k] = map[string]json.RawMessage{}
				}
				first, next := w.order[0], w.order[1]
				c.setup(w, first, now)
				r := w.run(t, now, wake)
				want := []string{first}
				if c.kept {
					want = []string{next}
				}
				if got := retires(r); !slices.Equal(got, want) {
					t.Fatalf("%s: retires %v, want %v: log %s", c.description, got, want, evLog(r))
				}
				if _, held := w.kids[first]; held != c.kept {
					t.Fatalf("%s: %s held %v, want %v", c.description, first, held, c.kept)
				}
			})
		}
	}
}

// #71gg D2 N6 review B1: the round a PR ends, its write path is not yet shed
// (Base held; shed runs after the deep reads), so what its form asks IS
// written that round. The world: three open PRs not ours and #100, held and
// open in the cache with a Base, merged on GitHub (its mark is due, so this
// full round reads it and ends it), one waiting create, a cap of 4. Asking a
// write, #100 is kept (a parked open PR gives the slot); asking nothing, it
// retires as the lowest rank. RED on 847955eb for the asking rows.
func TestN6AFormEndingThisRoundWithAWriteAskedIsNeverRetiredAtTheCap(t *testing.T) {
	now := time.Date(2026, 12, 3, 21, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		description string
		gh          string
		kept        bool
	}{
		{"its form asks nothing: retires", `{"kind":"pr","number":100,"labels":[]}`, false},
		{"its form asks a label GitHub does not have: kept", `{"kind":"pr","number":100,"labels":["x"]}`, true},
		{"its form was edited outside its write fields (an unknown key): kept", `{"kind":"pr","number":100,"labels":[],"bogus":1}`, true},
	} {
		t.Run(c.description, func(t *testing.T) {
			w := newCapWorld(t, capCase{live: []int{1, 2, 3, 100}, creates: 1, max: 4, ttl: 6 * time.Hour}, now)
			w.owned, w.unread = map[string]map[string]json.RawMessage{}, map[string]bool{}
			for k := range w.kids {
				w.owned[k] = map[string]json.RawMessage{}
			}
			k := ChildKey(capRepo, 100)
			w.gh.fakeGH.prs[capRepo][100].State = "MERGED"
			w.gh.fakeGH.wr = &fakeWrites{repoLabels: map[string]bool{"x": true}}
			e := w.st.Entities[k]
			e.MarkAt, e.Base = now.Add(-48*time.Hour), &Base{Labels: []string{}}
			w.owned[k]["gh"] = json.RawMessage(c.gh)
			r := w.run(t, now, false)
			if _, held := w.kids[k]; held != c.kept {
				t.Fatalf("%s: %s held %v, want %v: retires %v: log %s", c.description, k, held, c.kept, retires(r), evLog(r))
			}
			if !c.kept && !slices.Contains(r.Log, k+": ended, retired at the cap") {
				t.Fatalf("%s: #100 did not end and retire at the cap this round: log %s", c.description, evLog(r))
			}
			if e2 := w.st.Entities[k]; c.kept && (e2 == nil || !e2.EndedAt.Equal(now)) {
				t.Fatalf("%s: #100 did not end this round: log %s", c.description, evLog(r))
			}
			if len(retires(r)) != 1 {
				t.Fatalf("%s: retires %v, want exactly one form to give the create its slot: log %s", c.description, retires(r), evLog(r))
			}
		})
	}
}
