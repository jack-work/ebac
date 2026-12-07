package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// #71aa (11-30 23:50Z): praxis adopt wrote praxis.* on two issue forms; no
// round re-rendered the bodies, GitHub kept the old text.

const praxisSpec = `{"topic":"Effort ledger","k":0,"n":1,"summary":"One outcome","delivers":"the ledger is live","status":"in-progress"}`

// bodyWorld: issue 41 of acme/widget held by an explicit rule, its author
// given; the first round mints its form.
func bodyWorld(t *testing.T, author string) (*writeWorld, *Issue) {
	t.Helper()
	is := synthIssue(41, author, "A body a person wrote.\n")
	is.ID = "I_00000041"
	gh := &fakeGH{t: t, failLand: -1, children: map[string]string{}, search: map[string][]int{},
		prs: map[string]map[int]*PR{"acme/widget": {}}, issues: map[string]map[int]*Issue{"acme/widget": {41: is}},
		wr: &fakeWrites{repoLabels: map[string]bool{}}}
	c, ttl := cfg(t, `{"repos":["acme/widget"],"rules":[{"repo":"acme/widget","issues":[41]}]}`)
	w := &writeWorld{t: t, gh: gh, c: c, ttl: ttl, forms: map[string]map[string]json.RawMessage{}, now: t0, ours: "our-author",
		critic: &model.Critic{Name: "ghc", Source: model.SourceGHCache, Write: true, GHWrite: &model.GHWrite{Ours: "our-author",
			Scope:  model.GHScope{Repos: []string{"acme/widget"}, Authors: []string{"our-author"}},
			Fields: model.GHWriteFields}, Maintainer: trustedMaint}}
	w.round()
	if _, ok := w.forms[IssueKey("acme/widget", 41)]; !ok {
		t.Fatalf("the issue form was not minted: log %v", w.r.Log)
	}
	return w, is
}

func (w *writeWorld) adopt(spec string) {
	w.forms[IssueKey("acme/widget", 41)]["praxis"] = json.RawMessage(spec)
}

func (w *writeWorld) next() Result {
	w.now = w.now.Add(10 * time.Minute)
	return w.round()
}

func bodyEdits(w *writeWorld) int {
	n := 0
	for _, m := range w.gh.wr.mutations {
		if strings.Contains(m, "updateIssue(input") {
			n++
		}
	}
	return n
}

func rendered(t *testing.T, spec string) string {
	t.Helper()
	b, err := renderPraxisBody(json.RawMessage(spec), 41)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// praxis adopt on an issue the ours login wrote: the next round re-renders
// its body on GitHub (read back), the form shows it, and nothing is written
// again while the praxis keys stand.
func TestPraxisAdoptReRendersTheIssueBody(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	w.adopt(praxisSpec)
	r := w.next()
	if bodyEdits(w) != 1 || is.Body != rendered(t, praxisSpec) {
		t.Fatalf("body edits %d, GitHub body %q (want 1 and the rendered body): log %v", bodyEdits(w), is.Body, r.Log)
	}
	var g struct {
		Body Body `json:"body"`
	}
	_ = json.Unmarshal(w.forms[IssueKey("acme/widget", 41)]["gh"], &g)
	if g.Body.Hash != hash12(is.Body) {
		t.Fatalf("the form's gh.body.hash %s is not the rendered body's %s", g.Body.Hash, hash12(is.Body))
	}
	w.next()
	if bodyEdits(w) != 1 {
		t.Fatalf("a round with the praxis keys unchanged wrote the body again (%d edits)", bodyEdits(w))
	}
	// A praxis edit (what it delivers moves) renders again.
	moved := strings.Replace(praxisSpec, `"the ledger is live"`, `"the ledger is live and read back"`, 1)
	w.adopt(moved)
	w.next()
	if bodyEdits(w) != 2 || is.Body != rendered(t, moved) {
		t.Fatalf("a praxis edit was not re-rendered: %d edits, body %q", bodyEdits(w), is.Body)
	}
}

// GitHub's body changed outside praxis since the cache read it: one conflict
// alarm and no write, also in later rounds, until a seat acks it.
func TestPraxisBodyMovedOutsidePraxisAlarmsUntilAcked(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Body, is.UpdatedAt = "A person edited it on GitHub.\n", "2026-11-30T23:55:00Z"
	w.adopt(praxisSpec)
	w.next()
	w.next()
	if bodyEdits(w) != 0 {
		t.Fatalf("the body was rewritten over an edit made outside praxis (%d edits)", bodyEdits(w))
	}
	k := IssueKey("acme/widget", 41)
	if !strings.Contains(string(w.forms[k]["sync"]), `"conflict"`) || !strings.Contains(string(w.forms[k]["sync"]), `"body"`) {
		t.Fatalf("no sync.alarm.conflict.body on the form: %s", w.forms[k]["sync"])
	}
	var sy map[string]any
	_ = json.Unmarshal(w.forms[k]["sync"], &sy)
	sy["alarm"].(map[string]any)["conflict"].(map[string]any)["body"].(map[string]any)["ack"] = true
	w.forms[k]["sync"] = mustJSON(sy)
	w.next()
	if bodyEdits(w) != 1 || is.Body != rendered(t, praxisSpec) {
		t.Fatalf("after the ack: %d edits, body %q (want the rendered body written once)", bodyEdits(w), is.Body)
	}
}

// Another author's issue is never rewritten: a write-refused alarm, no write.
func TestPraxisBodyOfAnotherAuthorsIssueIsNeverWritten(t *testing.T) {
	w, _ := bodyWorld(t, "someone-else")
	w.adopt(praxisSpec)
	w.next()
	if bodyEdits(w) != 0 {
		t.Fatalf("another author's issue body was rewritten (%d edits)", bodyEdits(w))
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); !strings.Contains(s, "write-refused") || !strings.Contains(s, "not ours") {
		t.Fatalf("no write-refused alarm naming the author: %s", s)
	}
}

// An issue the cache created is seeded at first sight (its body was rendered
// at create), not rewritten for that alone; a later praxis edit renders.
func TestPraxisBodyOfACreatedIssueIsSeededNotRewritten(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	k := IssueKey("acme/widget", 41)
	w.st.OurIssues = map[string]Ref{k: {Repo: "acme/widget", N: 41, Issue: true}}
	w.adopt(praxisSpec) // the minted praxis keys; GitHub's body is another text
	w.next()
	if bodyEdits(w) != 0 {
		t.Fatalf("a created issue was rewritten at first sight (%d edits)", bodyEdits(w))
	}
	moved := strings.Replace(praxisSpec, `"the ledger is live"`, `"the ledger is live and read back"`, 1)
	w.adopt(moved)
	w.next()
	if bodyEdits(w) != 1 || is.Body != rendered(t, moved) {
		t.Fatalf("a praxis edit of a created issue: %d edits, body %q", bodyEdits(w), is.Body)
	}
}

// A praxis key change wakes a write round (sdk/model wake paths).
func TestPraxisKeysWake(t *testing.T) {
	for _, p := range []string{"praxis", "praxis.status", "praxis.children"} {
		if !model.GHCacheWakes(p) {
			t.Fatalf("%s does not wake a write round", p)
		}
	}
}

// Review B1: a body edit GitHub refuses is tried once, not re-sent every
// round (nor read deep again) until the praxis keys move.
func TestPraxisBodyRefusedByGitHubIsNotResentEveryRound(t *testing.T) {
	w, _ := bodyWorld(t, "our-author")
	w.gh.wr.failMutate = func(q string) error {
		if strings.Contains(q, "updateIssue(input") {
			return fmt.Errorf("mutation: updateIssue: FORBIDDEN")
		}
		return nil
	}
	w.adopt(praxisSpec)
	w.next()
	w.next()
	w.next()
	if bodyEdits(w) != 1 {
		t.Fatalf("a refused body edit was sent %d times over three rounds (want once)", bodyEdits(w))
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); !strings.Contains(s, "write-refused") {
		t.Fatalf("no write-refused alarm: %s", s)
	}
	moved := strings.Replace(praxisSpec, `"the ledger is live"`, `"the ledger is live and read back"`, 1)
	w.gh.wr.failMutate = nil
	w.adopt(moved)
	w.next()
	if bodyEdits(w) != 2 {
		t.Fatalf("a praxis edit after the refusal was not tried (%d edits)", bodyEdits(w))
	}
}

// With the praxis keys unchanged, a later edit of the body on GitHub is
// left alone: no write, no alarm (only a praxis change renders).
func TestPraxisBodyEditedOnGitHubWithPraxisUnchangedIsLeftAlone(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	w.adopt(praxisSpec)
	w.next()
	is.Body, is.UpdatedAt = "A person's later text.\n", "2026-12-01T00:30:00Z"
	w.next()
	w.next()
	if bodyEdits(w) != 1 || is.Body != "A person's later text.\n" {
		t.Fatalf("%d edits, body %q (want the one render, then the person's text left alone)", bodyEdits(w), is.Body)
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); strings.Contains(s, `"conflict"`) || strings.Contains(s, "write-refused") {
		t.Fatalf("an alarm with the praxis keys unchanged: %s", s)
	}
}
