package keel

import (
	"context"
	"encoding/json"
	"errors"
	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"reflect"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func allStamped(string, Verdict) bool { return true }

func TestUnstampedVerdictsCountAsMissing(t *testing.T) {
	cfg := ReviewConfig{Doc: "d.md", Ref: "refs/heads/main", Reviewers: []string{"reviewer"}}
	v := map[string]Verdict{"reviewer": {Verdict: "pass", Ref: "refs/heads/main", Rev: "r2"}}
	got := reviewState(cfg, true, v, nil, "r2", func(string, Verdict) bool { return false })
	if got.State != "waiting" || !reflect.DeepEqual(got.Unstamped, []string{"reviewer"}) {
		t.Fatalf("%+v", got)
	}
}

func TestReviewStateArms(t *testing.T) {
	cfg := ReviewConfig{Doc: "d.md", Reviewers: []string{"reviewer", "gatekeeper"}}
	open := map[string]IndexEntry{"a": {Path: "d.md"}, "b": {Path: "d.md", Resolved: true}, "c": {Path: "other.md"}}
	closed := map[string]IndexEntry{"b": {Path: "d.md", Resolved: true}}
	pass := Verdict{Verdict: "pass", Rev: "r2"}
	cases := []struct {
		name     string
		verdicts map[string]Verdict
		index    map[string]IndexEntry
		rev      string
		want     ReviewState
	}{
		{"all pass, nothing open", map[string]Verdict{"reviewer": pass, "gatekeeper": pass}, closed, "r2",
			ReviewState{State: "pass", Doc: "d.md", Rev: "r2", RevChecked: true}},
		{"all pass but a thread open", map[string]Verdict{"reviewer": pass, "gatekeeper": pass}, open, "r2",
			ReviewState{State: "waiting", Doc: "d.md", Rev: "r2", RevChecked: true, Open: 1}},
		{"one missing", map[string]Verdict{"reviewer": pass}, closed, "r2",
			ReviewState{State: "waiting", Doc: "d.md", Rev: "r2", RevChecked: true, Missing: []string{"gatekeeper"}}},
		{"one stale", map[string]Verdict{"reviewer": pass, "gatekeeper": {Verdict: "pass", Rev: "r1"}}, closed, "r2",
			ReviewState{State: "waiting", Doc: "d.md", Rev: "r2", RevChecked: true, Stale: []string{"gatekeeper"}}},
		{"changes wins", map[string]Verdict{"reviewer": {Verdict: "changes", Rev: "r2"}, "gatekeeper": {Verdict: "comment", Rev: "r2"}}, closed, "r2",
			ReviewState{State: "changes", Doc: "d.md", Rev: "r2", RevChecked: true, ChangesBy: []string{"reviewer"}, Pending: []string{"gatekeeper"}}},
		{"stale changes do not count", map[string]Verdict{"reviewer": {Verdict: "changes", Rev: "r1"}, "gatekeeper": pass}, closed, "r2",
			ReviewState{State: "waiting", Doc: "d.md", Rev: "r2", RevChecked: true, Stale: []string{"reviewer"}}},
		{"invalid verdict", map[string]Verdict{"reviewer": {Verdict: "lgtm", Rev: "r2"}, "gatekeeper": pass}, closed, "r2",
			ReviewState{State: "waiting", Doc: "d.md", Rev: "r2", RevChecked: true, Invalid: []string{"reviewer"}}},
		{"rev unknown fails closed", map[string]Verdict{"reviewer": pass, "gatekeeper": pass}, closed, "",
			ReviewState{State: "waiting", Doc: "d.md"}},
	}
	for _, c := range cases {
		if got := reviewState(cfg, true, c.verdicts, c.index, c.rev, allStamped); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
	// No reviewers named: never pass, whatever verdicts are present (the pool is never derived from them).
	if got := reviewState(ReviewConfig{Doc: "d.md"}, true, map[string]Verdict{"reviewer": pass}, closed, "r2", allStamped); got.State != "waiting" {
		t.Errorf("implicit pool passed: %+v", got)
	}
	// An unstamped review key never passes.
	if got := reviewState(cfg, false, map[string]Verdict{"reviewer": pass, "gatekeeper": pass}, closed, "r2", allStamped); got.State != "waiting" || !got.ConfigUnstamped {
		t.Errorf("unstamped config: %+v", got)
	}
	if got := reviewState(ReviewConfig{Doc: "d.md", Reviewers: []string{"reviewer"}}, true, map[string]Verdict{"reviewer": pass}, closed, "", allStamped); got.State != "waiting" || got.RevChecked {
		t.Errorf("pass verdict, unknown rev: %+v, want waiting", got)
	}
	if got := reviewState(ReviewConfig{Doc: "d.md"}, true, nil, closed, "r2", allStamped); got.State != "waiting" {
		t.Errorf("no verdicts: %+v", got)
	}
}

func TestReadReviewParsesAndRefuses(t *testing.T) {
	keys := map[string]json.RawMessage{
		keelcfg.ReviewKey:  json.RawMessage(`{"doc":"d.md","ref":"refs/heads/main","reviewers":["reviewer"]}`),
		keelcfg.VerdictKey: json.RawMessage(`{"reviewer":{"verdict":"pass","rev":"r2","at":"2026-11-19T20:00:00Z"},"gatekeeper":"nonsense"}`),
	}
	cfg, v, ok, err := readReview(keys)
	if err != nil || !ok || cfg.Doc != "d.md" || v["reviewer"].Rev != "r2" || v["gatekeeper"].Verdict != "unreadable" {
		t.Fatalf("cfg %+v v %+v ok %v err %v", cfg, v, ok, err)
	}
	if _, _, ok, err := readReview(map[string]json.RawMessage{}); ok || err != nil {
		t.Fatalf("absent: ok %v err %v", ok, err)
	}
	if _, _, ok, err := readReview(map[string]json.RawMessage{keelcfg.ReviewKey: json.RawMessage(`{"reviewers":["x"]}`)}); ok || err == nil {
		t.Fatalf("no doc: ok %v err %v", ok, err)
	}
}

// roundKeys is a round's keys: a review of d.md (reviewer: reviewer), the
// verdicts, the core's check, and the review_state now on the form.
func roundKeys(config bool, valid bool, onForm json.RawMessage) map[string]json.RawMessage {
	cfg := ReviewConfig{Doc: "d.md", Ref: "refs/heads/main", Reviewers: []string{"reviewer"}, AuthorRole: "builder"}
	v := Verdict{Verdict: "pass", Ref: "refs/heads/main", Rev: "r9"}
	chk := model.KeelReviewCheck{Config: config, Roles: map[string]model.KeelRoleCheck{"reviewer": {Valid: valid}}}
	keys := map[string]json.RawMessage{
		keelcfg.ReviewKey:  model.MustJSON(cfg),
		keelcfg.VerdictKey: model.MustJSON(map[string]Verdict{"reviewer": v}),
		CheckKey:           model.MustJSON(chk),
	}
	if onForm != nil {
		keys[keelcfg.ReviewStateKey] = onForm
	}
	return keys
}

func roundState(t *testing.T, keys map[string]json.RawMessage) (ReviewState, bool) {
	t.Helper()
	rep := &plugin.Reply{}
	w := &model.Critic{Name: "k", FormID: "@00000000000000000000000000000017", Mode: model.ModeKeel, Keel: &model.KeelRef{Repo: repo}}
	reviewRound(context.Background(), nil, rep, w, &model.KeelState{}, keys)
	raw, set := rep.Set[keelcfg.ReviewStateKey]
	var rs ReviewState
	_ = json.Unmarshal(raw, &rs)
	return rs, set
}

func stubHead(t *testing.T, rev string, threads []Thread, err error) {
	t.Helper()
	old := RefHead
	RefHead = func(context.Context, *Client, string, string, string) (string, []Thread, error) {
		return rev, threads, err
	}
	t.Cleanup(func() { RefHead = old })
}

var closedDoc = []Thread{{ID: "a", Resolved: true}}

func TestReviewRoundPassesOnlyOnTheCoresCheckAndFreshFacts(t *testing.T) {
	stubHead(t, "r9", closedDoc, nil)
	if rs, _ := roundState(t, roundKeys(true, true, nil)); rs.State != "pass" || !rs.RevChecked {
		t.Fatalf("all good: %+v", rs)
	}
	if rs, _ := roundState(t, roundKeys(true, false, nil)); rs.State != "waiting" || len(rs.Unstamped) != 1 {
		t.Errorf("core says the verdict does not count: %+v", rs)
	}
	if rs, _ := roundState(t, roundKeys(false, true, nil)); rs.State != "waiting" || !rs.ConfigUnstamped {
		t.Errorf("core says the review key is unstamped: %+v", rs)
	}
	keys := roundKeys(true, true, nil)
	delete(keys, CheckKey)
	if rs, _ := roundState(t, keys); rs.State != "waiting" {
		t.Errorf("no core check: %+v", rs)
	}
	stubHead(t, "r9", []Thread{{ID: "a"}}, nil)
	if rs, _ := roundState(t, roundKeys(true, true, nil)); rs.State != "waiting" || rs.Open != 1 {
		t.Errorf("an open thread: %+v", rs)
	}
}

// F3/F4: nothing is carried from earlier rounds. No threads this round and
// keel unreadable: waiting; the rev read failing: waiting, rev_checked false.
func TestReviewRoundFailsClosedOnUnreadableFacts(t *testing.T) {
	stubHead(t, "r9", closedDoc, errors.New("keel down")) // a value with the error must not be used
	if rs, _ := roundState(t, roundKeys(true, true, nil)); rs.State != "waiting" || rs.RevChecked {
		t.Errorf("rev unreadable: %+v", rs)
	}
}

// N3: a hand-written review_state does not survive a round; an equal one is
// not rewritten.
func TestReviewRoundRewritesAHandWrittenState(t *testing.T) {
	stubHead(t, "r9", closedDoc, nil)
	forged := json.RawMessage(`{"state":"pass","doc":"d.md","rev":"r9","rev_checked":true,"open":0}`)
	rs, set := roundState(t, roundKeys(true, false, forged))
	if !set || rs.State != "waiting" {
		t.Fatalf("forged pass kept: set %v %+v", set, rs)
	}
	computed, _ := roundState(t, roundKeys(true, false, nil))
	if _, set := roundState(t, roundKeys(true, false, model.MustJSON(computed))); set {
		t.Fatal("an equal state was rewritten")
	}
	rep := &plugin.Reply{}
	w := &model.Critic{Name: "k", Mode: model.ModeKeel, Keel: &model.KeelRef{Repo: repo}}
	reviewRound(context.Background(), nil, rep, w, &model.KeelState{}, map[string]json.RawMessage{keelcfg.ReviewStateKey: forged})
	if len(rep.Unset) != 1 || rep.Unset[0] != keelcfg.ReviewStateKey {
		t.Fatalf("no review configured: unset %v", rep.Unset)
	}
}
