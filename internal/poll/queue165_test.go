package poll

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gluck/ebac/internal/form"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// #165 (August auto-requeue): the core's queue writes. Literal oracles: the entry keys below are
// model.QueueEntryKey of their praxis ids, computed outside ebac (sha256sum; see sdk/model/queuewrite165_test.go).
const (
	qForm  = "@0000000000000000000000000000e663"
	qOther = "@0000000000000000000000000000e664"
	qID    = "000000000001"
	qKey   = "queue.burrow-walnut" // QueueEntryKey(qID)
	qID2   = "0123456789ab"
	qKey2  = "queue.velvet-arbor" // QueueEntryKey(qID2)
)

func qEntry(id string) json.RawMessage {
	return raw(`{"kind":"work","state":"posted","state_at":"2026-12-04T23:00:00Z","title":"[Example][1-2] One outcome","praxis_id":"` + id +
		`","issue":1001,"owner":"@0000000a","requested_by":"@0000000a","priority":5,"acceptance":"A checkable result","source":"praxis sync: example/repo#1001","by":"sync"}`)
}

func qWrite(key string, entry json.RawMessage) plugin.FormWrite {
	return plugin.FormWrite{Queue: qForm, Set: map[string]json.RawMessage{key: entry}}
}

func qCritic() *model.Critic {
	return &model.Critic{Name: "gh-cache", Source: model.SourceGHCache, QueueWrite: &model.QueueWrite{Forms: []string{qForm}}}
}

// queueStore is a Store whose Commit applies build to in-memory forms (top-level keys), counting commits per form.
func queueStore(t *testing.T, forms map[string]map[string]json.RawMessage, commits map[string]int, fail error) *form.Store {
	st := &form.Store{Root: t.TempDir()}
	st.CommitFn = func(_ context.Context, id string, build func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string)) error {
		commits[id]++
		if fail != nil {
			return fail
		}
		cur := forms[id]
		if cur == nil {
			cur = map[string]json.RawMessage{}
			forms[id] = cur
		}
		set, gone := build(cur, form.EbacState{})
		for k, v := range set {
			cur[k] = v
		}
		for _, k := range gone {
			delete(cur, k)
		}
		return nil
	}
	return st
}

func shapeForm(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "queue165", "queue-form-shape.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A granted write of a posted work entry under its praxis id's key lands on the queue form beside every entry already
// there (each kept as it was), once; the same write again (a lost answer, a replay) leaves the entry: exists, no
// write. RED today: the core has no queue write (the entry never appears); RED if the patch drops or rewrites the
// other entries, or a replay writes again.
func TestAGrantedQueueWriteLandsOnceBesideTheOtherEntries(t *testing.T) {
	forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t)}
	before := model.ObjectOf(forms[qForm]["queue"])
	commits := map[string]int{}
	p := &Poller{Store: queueStore(t, forms, commits, nil), Out: &strings.Builder{}}
	w := qCritic()
	rep := &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID))}}
	if err := ValidateForms(w, rep); err != nil {
		t.Fatalf("a valid queue write refused the reply: %v", err)
	}
	if err := p.landForms(context.Background(), w, rep); err != nil {
		t.Fatalf("round: %v", err)
	}
	if got := w.Runtime.QueueResults[qID]; got != model.QueueLanded || w.Runtime.FormsLanded != 1 {
		t.Fatalf("result %q landed %d, want landed 1", got, w.Runtime.FormsLanded)
	}
	after := model.ObjectOf(forms[qForm]["queue"])
	if len(after) != len(before)+1 || !jsonEqual(after["burrow-walnut"], qEntry(qID)) {
		t.Fatalf("queue after: %s", model.MustJSON(after))
	}
	for k, v := range before {
		if !jsonEqual(after[k], v) {
			t.Errorf("entry %s changed: %s -> %s", k, v, after[k])
		}
	}
	for _, k := range []string{"name", "queue-contract", "chartered"} {
		if !jsonEqual(forms[qForm][k], shapeForm(t)[k]) {
			t.Errorf("form key %s changed", k)
		}
	}
	// The replay: exists, nothing written.
	snapshot := string(model.MustJSON(forms[qForm]["queue"]))
	w2 := qCritic()
	if err := p.landForms(context.Background(), w2, rep); err != nil {
		t.Fatal(err)
	}
	if got := w2.Runtime.QueueResults[qID]; got != model.QueueExists || string(model.MustJSON(forms[qForm]["queue"])) != snapshot {
		t.Fatalf("replay: result %q, queue moved: %v", got, string(model.MustJSON(forms[qForm]["queue"])) != snapshot)
	}
}

// A key already holding ANOTHER praxis id's entry (a two-word collision, or a seat's entry) is never overwritten,
// whatever its state: refused collision. A form whose queue key is not an object is never replaced: bad-form.
// RED if either is overwritten.
func TestATakenKeyOrABadQueueIsNeverOverwritten(t *testing.T) {
	claimed := raw(`{"kind":"work","state":"claimed","claimed_by":"@0000000c","praxis_id":"ffffffffffff","title":"another"}`)
	seat := raw(`{"kind":"work","state":"posted","title":"a seat's own entry"}`)
	for _, tc := range []struct {
		name  string
		queue json.RawMessage
		want  string
	}{
		{"another praxis id, claimed", raw(`{"burrow-walnut":` + string(claimed) + `}`), model.QueueRefused + model.QueueCollision},
		{"a seat's entry (no praxis id)", raw(`{"burrow-walnut":` + string(seat) + `}`), model.QueueRefused + model.QueueCollision},
		{"queue is a string", raw(`"x"`), model.QueueRefused + model.QueueBadForm},
		{"queue is null", raw(`null`), model.QueueRefused + model.QueueBadForm},
		{"queue is an array", raw(`[]`), model.QueueRefused + model.QueueBadForm},
	} {
		forms := map[string]map[string]json.RawMessage{qForm: {"queue": tc.queue}}
		p := &Poller{Store: queueStore(t, forms, map[string]int{}, nil), Out: &strings.Builder{}}
		w := qCritic()
		if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID))}}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := w.Runtime.QueueResults[qID]; got != tc.want || !jsonEqual(forms[qForm]["queue"], tc.queue) {
			t.Errorf("%s: result %q (want %q), queue now %s", tc.name, got, tc.want, forms[qForm]["queue"])
		}
	}
}

// Every refusal clause, one row each: the write never reaches the store, the result names the clause, and the
// round does not fail (the plugin alarms next round). Control: the same critic's valid write lands. RED if any
// clause goes (its row lands) or a refusal fails the round.
func TestEveryQueueRefusalIsRecordedNotLanded(t *testing.T) {
	ok := qWrite(qKey, qEntry(qID))
	with := func(f func(*plugin.FormWrite)) plugin.FormWrite {
		fw := plugin.FormWrite{Queue: ok.Queue, Set: map[string]json.RawMessage{qKey: qEntry(qID)}}
		f(&fw)
		return fw
	}
	entry := func(s string) plugin.FormWrite { return qWrite(qKey, raw(s)) }
	noGrant := qCritic()
	noGrant.QueueWrite = nil
	emptyGrant := qCritic()
	emptyGrant.QueueWrite = &model.QueueWrite{}
	shortGrant := qCritic()
	shortGrant.QueueWrite = &model.QueueWrite{Forms: []string{"@00000000"}}
	for _, tc := range []struct {
		name string
		w    *model.Critic
		fw   plugin.FormWrite
		want string
	}{
		{"no trusted grant", noGrant, ok, model.QueueNoGrant},
		{"an empty grant", emptyGrant, ok, model.QueueNoGrant},
		{"a form not in the grant", qCritic(), with(func(fw *plugin.FormWrite) { fw.Queue = qOther }), model.QueueNotListed},
		{"a short form id", qCritic(), with(func(fw *plugin.FormWrite) { fw.Queue = "@00000000" }), model.QueueNotListed},
		{"a short form id, even granted", shortGrant, with(func(fw *plugin.FormWrite) { fw.Queue = "@00000000" }), model.QueueNotListed},
		{"also a child key", qCritic(), with(func(fw *plugin.FormWrite) { fw.Key = "repo-issue-1" }), model.QueueBadShape},
		{"also the inputs form", qCritic(), with(func(fw *plugin.FormWrite) { fw.Inputs = true }), model.QueueBadShape},
		{"also a retire", qCritic(), with(func(fw *plugin.FormWrite) { fw.Retire = true }), model.QueueBadShape},
		{"also a keep", qCritic(), with(func(fw *plugin.FormWrite) { fw.Keep = true }), model.QueueBadShape},
		{"also an unarchive", qCritic(), with(func(fw *plugin.FormWrite) { fw.Unarchive = true }), model.QueueBadShape},
		{"also an unset", qCritic(), with(func(fw *plugin.FormWrite) { fw.Unset = []string{"queue"} }), model.QueueBadShape},
		{"also an expect", qCritic(), with(func(fw *plugin.FormWrite) { fw.Expect = map[string]json.RawMessage{"queue": raw(`{}`)} }), model.QueueBadShape},
		{"also an expect-absent", qCritic(), with(func(fw *plugin.FormWrite) { fw.ExpectAbsent = []string{"x"} }), model.QueueBadShape},
		{"two entries", qCritic(), with(func(fw *plugin.FormWrite) { fw.Set[qKey2] = qEntry(qID2) }), model.QueueBadShape},
		{"no entry", qCritic(), with(func(fw *plugin.FormWrite) { fw.Set = nil }), model.QueueBadShape},
		{"three words", qCritic(), qWrite("queue.burrow-walnut-x", qEntry(qID)), model.QueueBadKey},
		{"uppercase", qCritic(), qWrite("queue.Burrow-walnut", qEntry(qID)), model.QueueBadKey},
		{"digits", qCritic(), qWrite("queue.burrow2-walnut", qEntry(qID)), model.QueueBadKey},
		{"bare queue.", qCritic(), qWrite("queue.", qEntry(qID)), model.QueueBadKey},
		{"dotted", qCritic(), qWrite("queue.x.y", qEntry(qID)), model.QueueBadKey},
		{"the whole queue", qCritic(), qWrite("queue", qEntry(qID)), model.QueueBadKey},
		{"another praxis id's key", qCritic(), qWrite(qKey2, qEntry(qID)), model.QueueBadKey},
		{"not an object", qCritic(), entry(`"posted"`), model.QueueBadEntry},
		{"no praxis id", qCritic(), entry(`{"kind":"work","state":"posted"}`), model.QueueBadEntry},
		{"a short praxis id", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"0001"}`), model.QueueBadEntry},
		{"kind handoff", qCritic(), entry(`{"kind":"handoff","state":"posted","praxis_id":"` + qID + `"}`), model.QueueBadEntry},
		{"state claimed", qCritic(), entry(`{"kind":"work","state":"claimed","praxis_id":"` + qID + `"}`), model.QueueBadEntry},
	} {
		forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t), qOther: shapeForm(t)}
		commits := map[string]int{}
		p := &Poller{Store: queueStore(t, forms, commits, nil), Out: &strings.Builder{}}
		rep := &plugin.Reply{Forms: []plugin.FormWrite{tc.fw}}
		if err := ValidateForms(tc.w, rep); err != nil {
			t.Errorf("%s: the reply refused: %v", tc.name, err)
			continue
		}
		if err := p.landForms(context.Background(), tc.w, rep); err != nil {
			t.Errorf("%s: the round failed: %v", tc.name, err)
		}
		res := ""
		for _, r := range tc.w.Runtime.QueueResults {
			res = r
		}
		if res != model.QueueRefused+tc.want || len(commits) != 0 || len(tc.w.Runtime.QueueResults) != 1 {
			t.Errorf("%s: result %v commits %v, want %q and no commit", tc.name, tc.w.Runtime.QueueResults, commits, model.QueueRefused+tc.want)
		}
	}
	// Control: the valid write lands.
	forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t)}
	commits := map[string]int{}
	w := qCritic()
	p := &Poller{Store: queueStore(t, forms, commits, nil), Out: &strings.Builder{}}
	if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: []plugin.FormWrite{ok}}); err != nil || w.Runtime.QueueResults[qID] != model.QueueLanded || commits[qForm] != 1 {
		t.Fatalf("control: %v %v %v", err, w.Runtime.QueueResults, commits)
	}
}

// Only the GitHub cache writes a queue form: any other source's reply carrying one is refused whole. RED if the
// source check goes.
func TestOnlyTheGitHubCacheWritesAQueueForm(t *testing.T) {
	for _, src := range []string{model.SourceKeelBranches, model.SourceScout, model.SourceApprove, model.SourceOrgApprove} {
		w := &model.Critic{Name: "x", Source: src, QueueWrite: &model.QueueWrite{Forms: []string{qForm}}}
		err := ValidateForms(w, &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID))}})
		if err == nil || !strings.Contains(err.Error(), "may not write a queue form: reply refused") {
			t.Errorf("%s: %v", src, err)
		}
	}
	if err := ValidateForms(qCritic(), &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID))}}); err != nil {
		t.Fatalf("control (gh-cache): %v", err)
	}
}

// A store failure on the queue form (unreadable, gone) is recorded as an error for the plugin to retry, never fails
// the round, and the writes around it still land. Results are this round's only. RED if it fails the round or
// stops the writes after it.
func TestAQueueStoreFailureIsRecordedAndTheRoundGoesOn(t *testing.T) {
	forms := map[string]map[string]json.RawMessage{}
	p := &Poller{Store: queueStore(t, forms, map[string]int{}, errors.New("no such form")), Out: &strings.Builder{}}
	w := qCritic()
	w.Runtime.QueueResults = map[string]string{"stale": model.QueueLanded}
	rep := &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID)), qWrite(qKey2, qEntry(qID2))}}
	if err := p.landForms(context.Background(), w, rep); err != nil {
		t.Fatalf("the round failed: %v", err)
	}
	if got := w.Runtime.QueueResults; len(got) != 2 || got[qID] != model.QueueError+"no such form" || got[qID2] != model.QueueError+"no such form" || w.Runtime.FormsLanded != 2 {
		t.Fatalf("results %v landed %d", got, w.Runtime.FormsLanded)
	}
}

// Live record (testing standard: a verbatim fixture for every validator): with EBAC_QUEUE_LIVE set to a verbatim
// copy of a regiment queue form (figaro form <id> -j; private, fleet side), a new entry lands beside every live
// entry unchanged, and a write aimed at a live key is refused collision. Skipped without it (the public tree runs
// the shape-alike above).
func TestTheQueueWriteOnALiveQueueForm(t *testing.T) {
	path := os.Getenv("EBAC_QUEUE_LIVE")
	if path == "" {
		t.Skip("EBAC_QUEUE_LIVE unset: the verbatim queue form lives on the fleet side")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &live); err != nil {
		t.Fatal(err)
	}
	before := model.ObjectOf(live["queue"])
	if len(before) < 5 {
		t.Fatalf("the live record has %d entries: not a queue form", len(before))
	}
	out, res := queuePatch(live, qKey, qEntry(qID))
	if _, taken := before["burrow-walnut"]; taken || res != model.QueueLanded {
		t.Fatalf("result %q", res)
	}
	after := model.ObjectOf(out["queue"])
	if len(after) != len(before)+1 {
		t.Fatalf("%d entries after, want %d", len(after), len(before)+1)
	}
	for k, v := range before {
		if !jsonEqual(after[k], v) {
			t.Errorf("live entry %s changed", k)
		}
	}
	for k := range before { // any live key: collision, nothing written
		if out, res := queuePatch(live, "queue."+k, qEntry(qID)); out != nil || res != model.QueueRefused+model.QueueCollision {
			t.Errorf("live key %s: %q", k, res)
		}
		break
	}
	t.Logf("records: %s LIVE_OK %d entries", path, len(before))
}
