package ghcache

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

const confessQueue = "@" + "0123456789abcdef0123456789abcdef"

// the cache's forms: #10 an August piece with a queue, #11 an August piece without one, #12 a plain issue
func confessPraxis(repo string, n int) (json.RawMessage, bool) {
	switch n {
	case 10:
		return json.RawMessage(`{"topic":"Async stamp","k":1,"n":2,"parent":9,"queue":"` + confessQueue + `","delivers":"d"}`), true
	case 11:
		return json.RawMessage(`{"topic":"Async stamp","k":2,"n":2,"parent":9}`), true
	case 12:
		return json.RawMessage(`{}`), true
	}
	return nil, false
}

func TestMergedIssues(t *testing.T) {
	got := mergedIssues([]int{10}, "Summary\n\nFixes #10\nPart of #11\nDesign: #4\n")
	if len(got) != 2 || got[0] != 10 || got[1] != 11 {
		t.Fatalf("issues %v, want [10 11]", got)
	}
}

// T1-T3 + follow-up: one entry per (merged PR, August issue with a queue), never again; no queue: an alarm; a
// plain issue: nothing; the core's answer ends the ask, no answer writes it again.
func TestConfessRound(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := &State{}
	m := []mergedPR{{Repo: "example/repo", URL: "https://github.example/example/repo/pull/90", N: 90, Issues: mergedIssues([]int{10}, "Part of #11\nFixes #12")}}
	w, notes := confessRound(m, confessPraxis, st, "gh-cache", "@00000001", nil, now)
	if len(w) != 1 || w[0].Queue != confessQueue {
		t.Fatalf("T1: writes %+v", w)
	}
	id := ConfessID("example/repo", 90, 10)
	raw, ok := w[0].Set[model.QueueEntryKey(id)]
	if !ok {
		t.Fatalf("T1: entry key %s missing in %v", model.QueueEntryKey(id), w[0].Set)
	}
	var e map[string]any
	_ = json.Unmarshal(raw, &e)
	if e["praxis_id"] != id || e["kind"] != "work" || e["state"] != "posted" || !strings.Contains(e["source"].(string), "gh-cache") ||
		!strings.Contains(e["requested_by"].(string), "gh-cache") || e["title"] != "confess #10 after PR #90 merged" {
		t.Fatalf("T1: entry %v", e)
	}
	for k := range e {
		if _, known := model.QueueEntryFields[k]; !known {
			t.Fatalf("T1: field %q is not a queue entry field", k)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes["pr-90-issue-11"], "no praxis.queue") {
		t.Fatalf("T2: notes %v", notes)
	}
	// review r1: the register's alarms are rebuilt every round, so the no-queue alarm is raised again on a round
	// that reads no merge (the ask stays in the state, and never writes)
	if w, notes := confessRound(nil, confessPraxis, st, "gh-cache", "@00000001", nil, now.Add(30*time.Second)); len(w) != 1 ||
		!strings.Contains(notes["pr-90-issue-11"], "no praxis.queue") {
		t.Fatalf("T2 next round: writes %d, notes %v", len(w), notes)
	}
	// the same merge read again, the core not answered yet: written again, no second ask
	w, _ = confessRound(m, confessPraxis, st, "gh-cache", "@00000001", nil, now.Add(time.Minute))
	if len(w) != 1 || len(st.Confess) != 2 {
		t.Fatalf("re-read: writes %d, asks %d (the entry + the no-queue record)", len(w), len(st.Confess))
	}
	// the core landed it: done, nothing more
	w, _ = confessRound(m, confessPraxis, st, "gh-cache", "@00000001", map[string]string{id: model.QueueLanded}, now.Add(2*time.Minute))
	if len(w) != 0 || st.Confess[id].QState != "done" {
		t.Fatalf("landed: writes %d, state %q", len(w), st.Confess[id].QState)
	}
	w, _ = confessRound(m, confessPraxis, st, "gh-cache", "@00000001", nil, now.Add(3*time.Minute))
	if len(w) != 0 {
		t.Fatalf("after done: writes %d", len(w))
	}
	// pruned after ConfessKeep
	confessRound(nil, confessPraxis, st, "gh-cache", "@00000001", nil, now.Add(ConfessKeep+time.Hour))
	if len(st.Confess) != 0 {
		t.Fatalf("not pruned: %d", len(st.Confess))
	}
}

func TestConfessRoundRefused(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := &State{}
	m := []mergedPR{{Repo: "example/repo", N: 91, Issues: []int{10}}}
	confessRound(m, confessPraxis, st, "gh-cache", "@00000001", nil, now)
	id := ConfessID("example/repo", 91, 10)
	w, notes := confessRound(nil, confessPraxis, st, "gh-cache", "@00000001", map[string]string{id: model.QueueRefused + model.QueueNotListed}, now.Add(time.Minute))
	if len(w) != 0 || st.Confess[id].QState != "refused" || !strings.Contains(notes["pr-91-issue-10"], "not-listed") {
		t.Fatalf("refused: writes %d, state %q, notes %v", len(w), st.Confess[id].QState, notes)
	}
}
