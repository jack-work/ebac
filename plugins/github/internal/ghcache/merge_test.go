package ghcache

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/jack-work/ebac/sdk/prbody"
)

// merge_ready (#92 P3). Synthesized fixtures only: example/repo#7 by "ours", head "h2", reviewers r1..r3.

func mergeSchema(t *testing.T) json.RawMessage {
	var s map[string]any
	if err := json.Unmarshal(pbSchema(t), &s); err != nil {
		t.Fatal(err)
	}
	s["merge"] = map[string]any{"pipelines": []string{"Rust PR", "Runtime PR"}, "checks": []string{"Owners"}, "approvals": 2, "bots": []string{"helper-bot"}, "proof_slot": "proof"}
	return mustJSON(s)
}

// readyGH is a PR every merge rule passes.
func readyGH() GH {
	return GH{Number: 7, Author: "ours", Head: "h2",
		Checks:  map[string]*Check{"Rust PR": {State: "pass"}, "Runtime PR": {State: "pass"}, "Owners": {State: "pass"}, "Other": {State: "fail"}},
		Reviews: map[string]RevAt{"r1": {State: "APPROVED", Sha: "h2"}, "r2": {State: "APPROVED", Sha: "h2"}}}
}

type mergeCase struct {
	e    *Entity
	g    GH
	form map[string]json.RawMessage
	gh   *pbGH
	pr   *PR
}

func (c mergeCase) run(t *testing.T) *MergeReady {
	t.Helper()
	if c.e == nil {
		c.e = &Entity{Repo: "example/repo", N: 7}
	}
	if c.gh == nil {
		c.gh = &pbGH{t: t, author: "ours", paths: []string{"src/a.go"}}
	}
	r := &pbRig{t: t, gh: c.gh, now: pbT0, schema: mergeSchema(t)}
	s := r.syncer()
	if c.pr == nil {
		c.pr = &PR{Number: 7, State: "OPEN"}
	}
	raw := s.mergeReady("k", c.e, c.pr, c.g, readForm(c.form))
	if raw == nil {
		return nil
	}
	var m MergeReady
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

// Each rule refuses exactly what it names; the ready row has nothing missing. RED if a rule goes.
func TestMergeReadyNamesEachMissingPart(t *testing.T) {
	mod := func(f func(g *GH)) GH { g := readyGH(); f(&g); return g }
	for _, c := range []struct {
		name    string
		g       GH
		form    map[string]json.RawMessage
		missing []string
		notes   []string
	}{
		{"ready", readyGH(), nil, nil, nil},
		{"a red pipeline", mod(func(g *GH) { g.Checks["Rust PR"] = &Check{State: "fail"} }), nil, []string{"pipeline Rust PR: fail at head"}, nil},
		{"a pending pipeline", mod(func(g *GH) { g.Checks["Runtime PR"] = &Check{State: "pending"} }), nil, []string{"pipeline Runtime PR: pending at head"}, nil},
		{"a red pipeline cited main-side red", mod(func(g *GH) { g.Checks["Rust PR"] = &Check{State: "fail"} }),
			map[string]json.RawMessage{"merge": json.RawMessage(`{"main_red":{"Rust PR":{"head":"h2","run":"main run 1234567"}}}`)}, nil,
			[]string{"pipeline Rust PR: red at head, main-side red cited (main run 1234567)"}},
		{"a pending pipeline is not excused by a citation", mod(func(g *GH) { g.Checks["Rust PR"] = &Check{State: "pending"} }),
			map[string]json.RawMessage{"merge": json.RawMessage(`{"main_red":{"Rust PR":{"head":"h2","run":"main run 1234567"}}}`)}, []string{"pipeline Rust PR: pending at head"}, nil},
		{"a citation for another head counts for nothing", mod(func(g *GH) { g.Checks["Rust PR"] = &Check{State: "fail"} }),
			map[string]json.RawMessage{"merge": json.RawMessage(`{"main_red":{"Rust PR":{"head":"h1","run":"main run 1234567"}}}`)}, []string{"pipeline Rust PR: fail at head"}, nil},
		{"one pipeline ran, the other not queued", mod(func(g *GH) { delete(g.Checks, "Runtime PR") }), nil, nil, nil},
		{"no pipeline ran, unenrolled", mod(func(g *GH) { delete(g.Checks, "Rust PR"); delete(g.Checks, "Runtime PR") }), nil, []string{"no PR pipeline ran at head"}, nil},
		{"the owners check absent", mod(func(g *GH) { delete(g.Checks, "Owners") }), nil, []string{"check Owners: absent at head"}, nil},
		{"the owners check red", mod(func(g *GH) { g.Checks["Owners"] = &Check{State: "fail"} }), nil, []string{"check Owners: fail at head"}, nil},
		{"one approval", mod(func(g *GH) { delete(g.Reviews, "r2") }), nil, []string{"human approvals at head: 1 of 2"}, nil},
		{"an approval on an older head", mod(func(g *GH) { g.Reviews["r2"] = RevAt{State: "APPROVED", Sha: "h1"} }), nil, []string{"human approvals at head: 1 of 2"}, nil},
		{"the author's own approval", mod(func(g *GH) {
			g.Reviews["r2"] = RevAt{State: "APPROVED", Sha: "h2"}
			g.Reviews["ours"] = RevAt{State: "APPROVED", Sha: "h2"}
			delete(g.Reviews, "r1")
		}),
			nil, []string{"human approvals at head: 1 of 2"}, nil},
		{"a bot's approval", mod(func(g *GH) {
			delete(g.Reviews, "r2")
			g.Reviews["helper-bot"] = RevAt{State: "APPROVED", Sha: "h2"}
			g.Reviews["x[bot]"] = RevAt{State: "APPROVED", Sha: "h2"}
		}),
			nil, []string{"human approvals at head: 1 of 2"}, nil},
		{"changes requested", mod(func(g *GH) { g.Reviews["r3"] = RevAt{State: "CHANGES_REQUESTED", Sha: "h1"} }), nil, []string{"changes requested by r3"}, nil},
		{"a dismissed request", mod(func(g *GH) { g.Reviews["r3"] = RevAt{State: "DISMISSED", Sha: "h1"} }), nil, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := mergeCase{g: c.g, form: c.form}.run(t)
			if m == nil || m.Ready != (len(c.missing) == 0) || !reflect.DeepEqual(m.Missing, c.missing) || !reflect.DeepEqual(m.Notes, c.notes) || m.Head != "h2" {
				t.Fatalf("got %+v\nwant missing %v notes %v", m, c.missing, c.notes)
			}
		})
	}
}

// An enrolled PR's slots are judged by the merge rules; "no pipeline queues" in its proof stands for pipelines not run.
func TestMergeReadyJudgesAnEnrolledPRsSlots(t *testing.T) {
	enrolled := &Entity{Repo: "example/repo", N: 7, PB: &PBState{}}
	none := func(g *GH) GH { delete(g.Checks, "Rust PR"); delete(g.Checks, "Runtime PR"); return *g }
	g := readyGH()
	for _, c := range []struct {
		name    string
		g       GH
		body    prbody.Values
		missing []string
	}{
		{"slots valid", readyGH(), prbody.Values{"summary": []string{"a change"}, "risk": "none - internal"}, nil},
		{"a required slot empty", readyGH(), prbody.Values{"risk": "none - internal"}, []string{"body: summary: required"}},
		{"no pipeline queues its paths", none(&g), prbody.Values{"summary": []string{"a change"}, "risk": "none - internal", "proof": "none - no pipeline queues docs/**"}, nil},
		{"no pipeline ran and the proof does not say so", none(&g), prbody.Values{"summary": []string{"a change"}, "risk": "none - internal"}, []string{"no PR pipeline ran at head"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := mergeCase{e: enrolled, g: c.g, form: map[string]json.RawMessage{"body": mustJSON(c.body)}}.run(t)
			if m == nil || !reflect.DeepEqual(m.Missing, c.missing) {
				t.Fatalf("got %+v want %v", m, c.missing)
			}
		})
		g = readyGH()
	}
	// The changed files cannot be read: the slots are not judged blind.
	gh := &pbGH{t: t, author: "ours", paths: []string{"src/a.go"}, more: true}
	m := mergeCase{e: enrolled, g: readyGH(), form: map[string]json.RawMessage{"body": mustJSON(prbody.Values{"summary": []string{"a"}, "risk": "none - x"})}, gh: gh}.run(t)
	if !reflect.DeepEqual(m.Missing, []string{fmt.Sprintf("body: more than %d changed files", MaxPRFiles)}) {
		t.Fatalf("got %+v", m)
	}
}

// No schema with merge rules, or a PR not open: no key.
func TestMergeReadyOnlyForOpenPRsOfARepoWithRules(t *testing.T) {
	r := &pbRig{t: t, gh: &pbGH{t: t}, now: pbT0, schema: pbSchema(t)} // no merge section
	s := r.syncer()
	if raw := s.mergeReady("k", &Entity{Repo: "example/repo", N: 7}, &PR{Number: 7, State: "OPEN"}, readyGH(), nil); raw != nil {
		t.Fatalf("no rules: %s", raw)
	}
	r.schema = mergeSchema(t)
	s = r.syncer()
	if raw := s.mergeReady("k", &Entity{Repo: "example/repo", N: 7}, &PR{Number: 7, State: "MERGED"}, readyGH(), nil); raw != nil {
		t.Fatalf("merged: %s", raw)
	}
}

// GitHub's latest opinionated reviews decide approvals and requests, however old; an automation's stamp under a
// person's credential is no human approval. RED if the old request is missed or the stamp counted.
func TestMergeReadyReadsEachReviewersNewestOpinion(t *testing.T) {
	op := func(who, state, sha, body string) Opinion {
		o := Opinion{Author: &Login{Login: who}, State: state, Body: body}
		o.Commit = &struct {
			Oid string `json:"oid"`
		}{Oid: sha}
		return o
	}
	pr := func(total int, ops ...Opinion) *PR {
		p := &PR{Number: 7, State: "OPEN"}
		p.Opinions.TotalCount, p.Opinions.Nodes = total, ops
		return p
	}
	for _, c := range []struct {
		name    string
		pr      *PR
		missing []string
	}{
		{"two humans at head", pr(2, op("r1", "APPROVED", "h2", ""), op("r2", "APPROVED", "h2", "")), nil},
		{"an old request past the newest 30 reviews", pr(3, op("r1", "APPROVED", "h2", ""), op("r2", "APPROVED", "h2", ""), op("r9", "CHANGES_REQUESTED", "h0", "")),
			[]string{"changes requested by r9"}},
		{"a stamp under a person's credential", pr(2, op("r1", "APPROVED", "h2", ""), op("r2", "APPROVED", "h2", "Submitted under `automaton`'s credential on the owner's behalf.")),
			[]string{"human approvals at head: 1 of 2"}},
		{"more reviewers than read", pr(25, op("r1", "APPROVED", "h2", ""), op("r2", "APPROVED", "h2", "")), []string{"more reviewers (25) than read (2)"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := readyGH()
			g.Reviews = nil // the newest-30 read saw none of them
			m := mergeCase{g: g, pr: c.pr}.run(t)
			if m == nil || !reflect.DeepEqual(m.Missing, c.missing) {
				t.Fatalf("got %+v want %v", m, c.missing)
			}
		})
	}
}
