package keel

// Fuzz: keel thread + feed parsing (what /threads and /events replies and the form's
// review keys decode into) never panics, on any reply a keel daemon or a cut proxy could send.
// scripts/fuzz.sh runs every target.

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func FuzzKeelThreadsAndFeed(f *testing.F) {
	f.Add([]byte(`{"doc/a.md":[{"id":"t1","anchor":{"file":"doc/a.md","startLine":5},"resolved":false,"comments":[{"id":"c1","author":"Figaro 6e9efc9e ⟩ admin","body":"hi"}]}]}`),
		[]byte(`[{"seq":3,"thread":"t1","comment":"c1","kind":"comment","author":"gluck","path":"doc/a.md"}]`), int64(0), true)
	f.Add([]byte(`{"doc/a.md":[{"id":"","anchor":null,"comments":null}],"":[]}`), []byte(`[{"seq":-1}]`), int64(5), false)
	f.Add([]byte(`{"x":[{"id":"t","comments":[{}]}]}`), []byte(`null`), int64(-1), true)
	f.Fuzz(func(t *testing.T, threads, events []byte, after int64, first bool) {
		var byPath map[string][]Thread
		if json.Unmarshal(threads, &byPath) != nil {
			return
		}
		var evs []FeedEvent
		_ = json.Unmarshal(events, &evs)
		ref := &model.KeelRef{Repo: "jack/notes", Feed: true, WaitingOn: []string{"gluck"}, Self: []string{"Figaro 6e9efc9e ⟩ admin"}}
		st := &model.KeelState{}
		if !first {
			st.Seen = map[string]string{}
		}
		_, _, _ = keelDiff(st, ref, byPath)
		_ = buildIndex(ref, byPath)
		_ = positions(byPath)
		_ = feedDiff(after, ref, evs, byPath)
	})
}

func FuzzKeelReadReview(f *testing.F) {
	f.Add([]byte(`{"review.config":{"roles":["a"]},"review.verdict.a":{"verdict":"pass","rev":"abc"}}`))
	f.Add([]byte(`{"review.config":7}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var keys map[string]json.RawMessage
		if json.Unmarshal(data, &keys) != nil {
			return
		}
		_, _, _, _ = readReview(keys)
		_, _ = resolveScope(&model.KeelState{}, keys)
	})
}
