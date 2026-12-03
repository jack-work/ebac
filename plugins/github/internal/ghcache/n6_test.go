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
	{"a comment create recorded, not yet posted: kept", func(w *capWorld, k string, now time.Time) {
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "creating", At: now.Add(-time.Hour), Ask: askHash("hi"), Body: "m\nhi"}}
	}, true},
	{"a comment create recorded 24 h and 1 s ago (past CreatedTTL): it no longer holds the slot", func(w *capWorld, k string, now time.Time) {
		w.st.Entities[k].CommentNew = map[string]*CommentNew{"x": {State: "creating", At: now.Add(-24*time.Hour - time.Second), Ask: askHash("hi"), Body: "m\nhi"}}
	}, false},
	{"a comment create recorded exactly 24 h ago (at CreatedTTL): kept", func(w *capWorld, k string, now time.Time) {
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
	{"a redo open: kept", func(w *capWorld, k string, now time.Time) { w.st.Entities[k].Redo = true }, true},
	{"an unparseable form, nothing recorded: nothing can be posted, retires", func(w *capWorld, k string, now time.Time) {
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
				w.owned = map[string]map[string]json.RawMessage{}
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
