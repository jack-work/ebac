package poll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/praxis"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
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
		`","issue":1001,"owner":"@0000000a","requested_by":"gh-cache for @0000000a (praxis split)","priority":5,"acceptance":"A checkable result","source":"gh-cache praxis split of example/repo#900: example/repo#1001 (praxis id ` + id + `)","by":"sync"}`)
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
// whatever its state: refused collision. A form that is no v0 queue form (no queue-contract, another version), or
// whose queue key is not an object, is never written: bad-form (review r1 W4: a config typo cannot write onto any
// form). RED if any of them is written.
func TestATakenKeyOrABadQueueIsNeverOverwritten(t *testing.T) {
	claimed := raw(`{"kind":"work","state":"claimed","claimed_by":"@0000000c","praxis_id":"ffffffffffff","title":"another"}`)
	seat := raw(`{"kind":"work","state":"posted","title":"a seat's own entry"}`)
	v0 := raw(`{"entries":"queue.<id>","version":"v0"}`)
	for _, tc := range []struct {
		name     string
		contract json.RawMessage // nil: none
		queue    json.RawMessage
		want     string
	}{
		{"another praxis id, claimed", v0, raw(`{"burrow-walnut":` + string(claimed) + `}`), model.QueueRefused + model.QueueCollision},
		{"a seat's entry (no praxis id)", v0, raw(`{"burrow-walnut":` + string(seat) + `}`), model.QueueRefused + model.QueueCollision},
		{"queue is a string", v0, raw(`"x"`), model.QueueRefused + model.QueueBadForm},
		{"queue is null", v0, raw(`null`), model.QueueRefused + model.QueueBadForm},
		{"queue is an array", v0, raw(`[]`), model.QueueRefused + model.QueueBadForm},
		{"no queue-contract", nil, raw(`{}`), model.QueueRefused + model.QueueBadForm},
		{"contract version v1", raw(`{"entries":"queue.<id>","version":"v1"}`), raw(`{}`), model.QueueRefused + model.QueueBadForm},
		{"contract not an object", raw(`"v0"`), raw(`{}`), model.QueueRefused + model.QueueBadForm},
	} {
		f := map[string]json.RawMessage{"queue": tc.queue}
		if tc.contract != nil {
			f["queue-contract"] = tc.contract
		}
		forms := map[string]map[string]json.RawMessage{qForm: f}
		p := &Poller{Store: queueStore(t, forms, map[string]int{}, nil), Out: &strings.Builder{}}
		w := qCritic()
		if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID))}}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := w.Runtime.QueueResults[qID]; got != tc.want || !jsonEqual(forms[qForm]["queue"], tc.queue) {
			t.Errorf("%s: result %q (want %q), queue now %s", tc.name, got, tc.want, forms[qForm]["queue"])
		}
	}
	// Control: the same empty queue under a v0 contract takes the entry.
	forms := map[string]map[string]json.RawMessage{qForm: {"queue-contract": v0, "queue": raw(`{}`)}}
	p := &Poller{Store: queueStore(t, forms, map[string]int{}, nil), Out: &strings.Builder{}}
	w := qCritic()
	if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, qEntry(qID))}}); err != nil || w.Runtime.QueueResults[qID] != model.QueueLanded {
		t.Fatalf("control: %v %v", err, w.Runtime.QueueResults)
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
		// review r1 B1: only the exact-case whitelisted fields, each of its type, within the bound.
		{"a forged claim", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","claimed_by":"@0000000c","lease_until":"2099-01-01T00:00:00Z"}`), model.QueueBadField},
		{"an unknown field", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","verdict":"PASS"}`), model.QueueBadField},
		{"case shadow: Kind beside kind", qCritic(), entry(`{"kind":"handoff","Kind":"work","state":"claimed","State":"posted","praxis_id":"` + qID + `"}`), model.QueueBadField},
		{"case: Praxis_id", qCritic(), entry(`{"kind":"work","state":"posted","Praxis_id":"` + qID + `"}`), model.QueueBadField},
		{"issue as a string", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","issue":"1001"}`), model.QueueBadField},
		{"priority a fraction", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","priority":5.5}`), model.QueueBadField},
		{"title a number", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","title":5}`), model.QueueBadField},
		{"title null", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","title":null}`), model.QueueBadField},
		{"title an object", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","title":{"a":1}}`), model.QueueBadField},
		{"over the size bound", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","source":"gh-cache praxis new: x","requested_by":"gh-cache for x","title":"` + strings.Repeat("a", model.QueueEntryMax) + `"}`), model.QueueTooBig},
		// #165b: the entry names the critic (gh-cache) and its trigger in source and requested_by.
		{"no source", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","requested_by":"gh-cache for @0000000a (praxis new)"}`), model.QueueNoSource},
		{"no requested_by", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","source":"gh-cache praxis new: example/repo#1001"}`), model.QueueNoSource},
		{"source not naming the cache", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","source":"praxis sync: example/repo#1001","requested_by":"gh-cache for @0000000a (praxis new)"}`), model.QueueNoSource},
		{"requested_by a bare role", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","source":"gh-cache praxis new: example/repo#1001","requested_by":"@0000000a"}`), model.QueueNoSource},
		{"source: a longer name sharing the prefix", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","source":"gh-cachex praxis new: x","requested_by":"gh-cache for x"}`), model.QueueNoSource},
		{"requested_by: a longer name sharing the prefix", qCritic(), entry(`{"kind":"work","state":"posted","praxis_id":"` + qID + `","source":"gh-cache praxis new: x","requested_by":"gh-cachex for x"}`), model.QueueNoSource},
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

// The core stores the entry re-encoded from its validated fields, never the plugin's bytes (review r1 B1): a
// duplicate key leaves ONE value, the one the check judged (the last, as decoded), and the stored bytes are the
// canonical encoding (literal oracle: sorted keys, no whitespace, a title's < as written). RED if the raw bytes
// are stored again.
func TestTheStoredEntryIsTheCheckedOneReEncoded(t *testing.T) {
	forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t)}
	p := &Poller{Store: queueStore(t, forms, map[string]int{}, nil), Out: &strings.Builder{}}
	w := qCritic()
	in := raw(`{ "state" : "posted", "kind":"handoff", "kind":"work", "praxis_id":"` + qID + `", "issue": 1001, "title":"a <b> & c", "source":"gh-cache s", "requested_by":"gh-cache r" }`)
	if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: []plugin.FormWrite{qWrite(qKey, in)}}); err != nil || w.Runtime.QueueResults[qID] != model.QueueLanded {
		t.Fatalf("%v %v", err, w.Runtime.QueueResults)
	}
	var q map[string]json.RawMessage
	_ = json.Unmarshal(forms[qForm]["queue"], &q)
	const want = `{"issue":1001,"kind":"work","praxis_id":"000000000001","requested_by":"gh-cache r","source":"gh-cache s","state":"posted","title":"a <b> & c"}`
	if got := string(q["burrow-walnut"]); got != want {
		t.Fatalf("stored\n got %s\nwant %s", got, want)
	}
}

// At most model.QueueMaxPerReply queue writes of one reply are judged; each one past it is refused over-cap,
// never committed (each costs a commit on another seat's form). RED if the cap goes.
func TestQueueWritesPerReplyAreCapped(t *testing.T) {
	forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t)}
	commits := map[string]int{}
	p := &Poller{Store: queueStore(t, forms, commits, nil), Out: &strings.Builder{}}
	w := qCritic()
	var fws []plugin.FormWrite
	ids := make([]string, model.QueueMaxPerReply+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("%012x", i+1)
		fws = append(fws, qWrite(model.QueueEntryKey(ids[i]), qEntry(ids[i])))
	}
	if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: fws}); err != nil {
		t.Fatal(err)
	}
	// #165b: the day cap (10) also holds: the writes between it and the reply cap are judged (one read each) and over-day, not over-cap.
	if commits[qForm] != model.QueueMaxPerReply || len(model.ObjectOf(forms[qForm]["queue"])) != 2+model.QueueMaxPerDay || w.Runtime.QueueResults[ids[model.QueueMaxPerReply]] != model.QueueRefused+model.QueueOverCap ||
		w.Runtime.QueueResults[ids[model.QueueMaxPerReply-1]] != model.QueueRefused+model.QueueOverDay {
		t.Fatalf("commits %d, last %q, the one before %q", commits[qForm], w.Runtime.QueueResults[ids[model.QueueMaxPerReply]], w.Runtime.QueueResults[ids[model.QueueMaxPerReply-1]])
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

// Live records (testing standard: a verbatim fixture for every validator; review r1 B2). EBAC_QUEUE_LIVE names a
// directory of verbatim copies, private, fleet side: queue-form.json (`figaro form <team queue form> -j`),
// issue-form.json (`figaro form <a gh-cache issue form carrying praxis> -j`) and trusted-ghcache-authority.json
// (the fleet's trusted authority of the gh-cache critic, its queue_write grant). Through the real paths: the
// grant is applied to a critic (Authority.Apply); praxis bad_queue passes the granted form id on the live issue and
// refuses a cut one; a work entry built from the live issue's values is judged (queueCheck) and lands on the live
// queue form beside every live entry unchanged; the same entry carrying a forged claim is refused bad-field and
// writes nothing; a write aimed at a live key is a collision. Skipped without it (the public tree runs the
// shape-alike above).
func TestTheQueueWriteOnALiveQueueForm(t *testing.T) {
	dir := os.Getenv("EBAC_QUEUE_LIVE")
	if dir == "" {
		t.Skip("EBAC_QUEUE_LIVE unset: the verbatim records live on the fleet side")
	}
	read := func(name string, v any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	live := map[string]json.RawMessage{}
	read("queue-form.json", &live)
	var issue map[string]any
	read("issue-form.json", &issue)
	var a model.Authority
	read("trusted-ghcache-authority.json", &a)
	before := model.ObjectOf(live["queue"])
	if len(before) < 5 {
		t.Fatalf("the live queue form has %d entries: not a queue form", len(before))
	}
	w := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache}
	a.Apply(w)
	if w.QueueWrite == nil || len(w.QueueWrite.Forms) != 1 {
		t.Fatalf("the trusted grant: %+v", w.QueueWrite)
	}
	qf := w.QueueWrite.Forms[0]

	// praxis bad_queue on the live issue: the granted id passes it, a cut one is refused.
	is, err := praxis.FromForm(issue)
	if err != nil {
		t.Fatal(err)
	}
	is.Queue = qf
	var ref *praxis.Refusal
	if err := praxis.ValidateUpdate(is, nil); errors.As(err, &ref) && ref.Rule == praxis.RuleBadQueue {
		t.Fatalf("the granted queue %s refused: %v", qf, err)
	}
	is.Queue = qf[:9]
	if err := praxis.ValidateUpdate(is, nil); !errors.As(err, &ref) || ref.Rule != praxis.RuleBadQueue {
		t.Fatalf("a cut queue id: %v", err)
	}

	// The work entry from the live issue's values, as the sync builds it.
	gh, _ := issue["gh"].(map[string]any)
	px, _ := issue["praxis"].(map[string]any)
	pid, _ := px["id"].(string)
	url, _ := gh["url"].(string)
	parts := strings.Split(url, "/")
	if !model.PraxisIDRe.MatchString(pid) || len(parts) < 7 {
		t.Fatalf("live issue: praxis id %q url %q", pid, url)
	}
	repo := parts[3] + "/" + parts[4]
	n, _ := gh["number"].(float64)
	by, _ := px["by"].(string)
	e := map[string]any{"kind": "work", "state": "posted", "state_at": "2026-12-05T00:00:00Z", "title": gh["title"], "praxis_id": pid,
		"issue": int64(n), "url": url, "repo": repo, "source": fmt.Sprintf("gh-cache praxis split of %s#%d: %s#%d (praxis id %s)", repo, int64(px["parent"].(float64)), repo, int64(n), pid), "owner": by,
		"requested_by": fmt.Sprintf("gh-cache for %s (praxis split)", by),
		"priority":     5, "by": "sync", "acceptance": px["delivers"]}
	if p, _ := px["parent"].(float64); p != 0 {
		e["parent"] = fmt.Sprintf("%s#%d", repo, int64(p))
	}
	key := model.QueueEntryKey(pid)
	if _, taken := before[strings.TrimPrefix(key, "queue.")]; taken {
		t.Fatalf("the live form already holds %s", key)
	}
	land := func(entry map[string]any) (map[string]json.RawMessage, *model.Critic) {
		t.Helper()
		cur := map[string]json.RawMessage{}
		for k, v := range live {
			cur[k] = v
		}
		forms := map[string]map[string]json.RawMessage{qf: cur}
		p := &Poller{Store: queueStore(t, forms, map[string]int{}, nil), Out: &strings.Builder{}}
		c := &model.Critic{Name: w.Name, Source: w.Source, QueueWrite: w.QueueWrite}
		if err := p.landForms(context.Background(), c, &plugin.Reply{Forms: []plugin.FormWrite{{Queue: qf, Set: map[string]json.RawMessage{key: model.MustJSON(entry)}}}}); err != nil {
			t.Fatal(err)
		}
		return cur, c
	}
	cur, c := land(e)
	if got := c.Runtime.QueueResults[pid]; got != model.QueueLanded {
		t.Fatalf("the live entry: %q", got)
	}
	after := model.ObjectOf(cur["queue"])
	if len(after) != len(before)+1 || !jsonEqual(after[strings.TrimPrefix(key, "queue.")], model.MustJSON(e)) {
		t.Fatalf("%d entries after (want %d), entry %s", len(after), len(before)+1, after[strings.TrimPrefix(key, "queue.")])
	}
	for k, v := range before {
		if !jsonEqual(after[k], v) {
			t.Errorf("live entry %s changed", k)
		}
	}
	// The same entry with a forged claim: refused, nothing written.
	forged := map[string]any{"claimed_by": "@0000000c"}
	for k, v := range e {
		forged[k] = v
	}
	cur, c = land(forged)
	if got := c.Runtime.QueueResults[pid]; got != model.QueueRefused+model.QueueBadField || !jsonEqual(cur["queue"], live["queue"]) {
		t.Fatalf("a forged claim: %q", got)
	}
	for k := range before { // any live key: collision, nothing written
		if out, res := queuePatch(live, "queue."+k, model.MustJSON(e)); out != nil || res != model.QueueRefused+model.QueueCollision {
			t.Errorf("live key %s: %q", k, res)
		}
		break
	}
	t.Logf("records: %s LIVE_OK %d entries, issue praxis id %s", dir, len(before), pid)
}

// #165b (the queue owner's condition): at most model.QueueMaxPerDay entries land on one queue form per UTC day.
// Past it a new entry is NOT posted (read, never written), the result says over-day, and the grant's Alert is told ONCE
// that day, naming the skipped praxis ids; later skips that day are recorded, not re-alerted. An entry that already
// exists does not count. The next UTC day starts at zero. RED if an 11th entry lands, the alert goes per round, or
// the count never resets.
func TestAQueueFormTakesAtMostTenEntriesADay(t *testing.T) {
	forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t)}
	commits := map[string]int{}
	var pings []string
	clock := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	p := &Poller{Store: queueStore(t, forms, commits, nil), Out: &strings.Builder{}, Now: func() time.Time { return clock },
		Send:   func(_ context.Context, to, msg string) error { pings = append(pings, to+" "+msg); return nil },
		Holder: func(context.Context, string) bool { return true }}
	w := qCritic()
	w.QueueWrite.Alert = "@0000000f"
	id := func(i int) string { return fmt.Sprintf("%012x", i) }
	write := func(i int) plugin.FormWrite { return qWrite(model.QueueEntryKey(id(i)), qEntry(id(i))) }
	round := func(is ...int) {
		t.Helper()
		var fws []plugin.FormWrite
		for _, i := range is {
			fws = append(fws, write(i))
		}
		if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: fws}); err != nil {
			t.Fatal(err)
		}
	}
	round(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12)
	if commits[qForm] != 12 || w.Runtime.QueueResults[id(10)] != model.QueueLanded ||
		w.Runtime.QueueResults[id(11)] != model.QueueRefused+model.QueueOverDay || w.Runtime.QueueResults[id(12)] != model.QueueRefused+model.QueueOverDay {
		t.Fatalf("day 1: commits %d results %v", commits[qForm], w.Runtime.QueueResults)
	}
	if after := model.ObjectOf(forms[qForm]["queue"]); len(after) != 12 { // the fixture's 2 + 10
		t.Fatalf("day 1: %d entries on the form, want 12", len(after))
	}
	want := "@0000000f gh-cache: 2 work entries not posted on queue " + qForm + " on 2026-12-05 (cap 10 a day): praxis ids " + id(11) + ", " + id(12) + "; post them by hand"
	if len(pings) != 1 || pings[0] != want {
		t.Fatalf("day 1 alert:\n got %q\nwant %q", pings, want)
	}
	// Later that day: skipped and recorded, no second alert; a replay of a landed entry does not count.
	clock = clock.Add(5 * time.Hour)
	round(1, 13)
	if w.Runtime.QueueResults[id(1)] != model.QueueExists || w.Runtime.QueueResults[id(13)] != model.QueueRefused+model.QueueOverDay || len(pings) != 1 ||
		len(w.Runtime.QueueDays[qForm].Skipped) != 3 || w.Runtime.QueueDays[qForm].Posted != 10 {
		t.Fatalf("later day 1: results %v pings %d day %+v", w.Runtime.QueueResults, len(pings), w.Runtime.QueueDays[qForm])
	}
	round(13) // the same skipped entry again: recorded once
	if len(w.Runtime.QueueDays[qForm].Skipped) != 3 || len(pings) != 1 {
		t.Fatalf("a repeated skip: day %+v pings %d", w.Runtime.QueueDays[qForm], len(pings))
	}
	// The next UTC day: the count starts again.
	clock = time.Date(2026, 12, 6, 0, 0, 1, 0, time.UTC)
	round(13)
	if w.Runtime.QueueResults[id(13)] != model.QueueLanded || w.Runtime.QueueDays[qForm].Day != "2026-12-06" || w.Runtime.QueueDays[qForm].Posted != 1 ||
		len(w.Runtime.QueueDays[qForm].Skipped) != 0 || len(pings) != 1 {
		t.Fatalf("day 2: results %v day %+v pings %d", w.Runtime.QueueResults, w.Runtime.QueueDays[qForm], len(pings))
	}
}

// Without an Alert in the grant the cap still holds; nobody is pinged. RED if the cap depends on the alert.
func TestTheDayCapHoldsWithoutAnAlertRole(t *testing.T) {
	forms := map[string]map[string]json.RawMessage{qForm: shapeForm(t)}
	commits := map[string]int{}
	pinged := 0
	p := &Poller{Store: queueStore(t, forms, commits, nil), Out: &strings.Builder{}, Now: func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC) },
		Send:   func(context.Context, string, string) error { pinged++; return nil },
		Holder: func(context.Context, string) bool { return true }}
	w := qCritic()
	var fws []plugin.FormWrite
	for i := 1; i <= model.QueueMaxPerDay+1; i++ {
		pid := fmt.Sprintf("%012x", i)
		fws = append(fws, qWrite(model.QueueEntryKey(pid), qEntry(pid)))
	}
	if err := p.landForms(context.Background(), w, &plugin.Reply{Forms: fws}); err != nil {
		t.Fatal(err)
	}
	if len(model.ObjectOf(forms[qForm]["queue"])) != 2+model.QueueMaxPerDay || w.Runtime.QueueResults[fmt.Sprintf("%012x", model.QueueMaxPerDay+1)] != model.QueueRefused+model.QueueOverDay || pinged != 0 {
		t.Fatalf("commits %d results %v pinged %d", commits[qForm], w.Runtime.QueueResults, pinged)
	}
}
