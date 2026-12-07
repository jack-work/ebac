package ghcache

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/prbody"
)

// #162 incident replay: a CLOSED PR (another author's) whose form a seat enrolled (prbody.enrolled true, slots on
// the form, no PB state) is never read deep again: not on a wake (the renderer's timed settle wake, or the core's
// follow of the cache's own form write) and not on the cadence. RED before #162: pbPending asked a body write
// every round (an ended entity holds no PB state, shed at each round's end) and each render re-armed a settle
// wake: a deep read every ~30 s.
func TestPB162AnEndedEnrolledPRIsNotReadDeepAgain(t *testing.T) {
	w := newWriteWorld(t, explicitPRs)
	w.schemas = map[string]json.RawMessage{"acme/widget": pbSchema(t)}
	k := ChildKey("acme/widget", 8)
	pr := w.gh.prs["acme/widget"][8]
	pr.State = "CLOSED"
	bump(pr)
	w.gh.calls = nil
	w.round()
	if n := deepOf(w.gh.calls, 8); n == 0 || w.st.Entities[k].EndedAt.IsZero() {
		t.Fatalf("fixture: the closing round read #8 deep %d time(s), ended at %v; want a deep read and an end", n, w.st.Entities[k].EndedAt)
	}
	w.editRaw(k, "prbody", mustJSON(map[string]bool{"enrolled": true}))
	w.editRaw(k, "body", mustJSON(oldValues))
	for i, wake := range []bool{true, true, true, false} {
		w.gh.calls = nil
		if wake {
			w.wake = map[string]bool{k: true}
		}
		r := w.round()
		if n := deepOf(w.gh.calls, 8); n != 0 {
			t.Fatalf("round %d (wake %v): the ended #8 read deep %d time(s), want 0", i, wake, n)
		}
		if at, ok := r.Rewake[k]; ok {
			t.Fatalf("round %d (wake %v): a settle wake of the ended #8 asked at %v", i, wake, at)
		}
	}
	if m := w.mutations(); len(m) != 0 {
		t.Fatalf("GitHub written for an ended PR: %q", m)
	}
}

// An ended PR's body is never rendered, even a seat's settled edit (#162): its write path is shed at the round's
// end, so a render could only re-arm a settle wake for ever. The OPEN row is the control: the same edit writes.
// RED if prbody's ended gate goes.
func TestPB162AnEndedPRIsNeverRendered(t *testing.T) {
	edit := prbody.Values{"summary": []string{"new"}, "risk": "none - old", "na": false}
	for _, c := range []struct {
		state  string
		writes int
	}{{"OPEN", 1}, {"CLOSED", 0}, {"MERGED", 0}} {
		r := newPBRig(t, ghOld)
		r.enrol()
		r.round(edit, yes()) // the edit starts its settle (the PR open)
		r.now = r.now.Add(PBSettle)
		s := r.syncer()
		owned := map[string]json.RawMessage{"body": mustJSON(edit), "prbody": mustJSON(map[string]bool{"enrolled": true})}
		out := s.prbody("k", r.e, &PR{ID: "PR_7", Number: 7, State: c.state, Body: r.gh.body, Author: &Login{Login: "ours"}}, r.g, readForm(owned))
		if len(r.gh.mutations) != c.writes {
			t.Fatalf("%s: %d body write(s) %q, want %d", c.state, len(r.gh.mutations), r.gh.mutations, c.writes)
		}
		if c.writes == 0 && (out.body != nil || out.prbody != nil || len(s.rewakes) != 0) {
			t.Fatalf("%s: rendered: body %s prbody %s rewakes %v", c.state, out.body, out.prbody, s.rewakes)
		}
	}
}

// #162 bound: a seat-asked deep read that changes nothing is not fired again for the same ask. Input: an open PR
// of ours enrolled by its form in a repo whose schema does not load, so the renderer never takes it (pbPending
// still asks). The ask's first wake reads it deep once; the same ask then costs no deep read on a wake or the
// cadence, and raises ONE futile-redo alarm. A changed ask, a moved PR, and an ask that went away and came back
// each fire once more. RED before #162: a deep read every round.
func TestA162AFutileSeatAskIsReadDeepOnceThenAlarms(t *testing.T) {
	w := newWriteWorld(t, explicitPRs)
	bad := json.RawMessage(`{"repo":"acme/widget"}`)
	if _, err := prbody.Load(bad); err == nil {
		t.Fatal("fixture: the schema loads")
	}
	w.schemas = map[string]json.RawMessage{"acme/widget": bad}
	k := ChildKey("acme/widget", 7)
	key := AlarmFutile + ".pending-write"
	pings := 0
	var last Result
	round := func(wake bool) int {
		w.t.Helper()
		w.gh.calls = nil
		if wake {
			w.wake = map[string]bool{k: true}
		}
		r := w.round()
		last = r
		for _, p := range r.Pings {
			if strings.Contains(p.Text, key) {
				pings++
			}
		}
		return deepOf(w.gh.calls, 7)
	}
	quiet := func(what string) {
		w.t.Helper()
		for i, wake := range []bool{true, true, false} {
			if n := round(wake); n != 0 {
				e := w.st.Entities[k]
				t.Fatalf("%s, round %d (wake %v): #7 read deep %d time(s), want 0 (futile %q digest %q pend %s alarms %v; log %q)",
					what, i, wake, n, e.Futile, e.Digest, mustJSON(e.Pend), alarms(e), last.Log)
			}
		}
	}
	w.editRaw(k, "prbody", mustJSON(map[string]bool{"enrolled": true}))
	if n := round(true); n != 1 {
		t.Fatalf("the ask's first wake read #7 deep %d time(s), want 1", n)
	}
	quiet("the same ask")
	if _, ok := w.st.Entities[k].Alarms[key]; !ok || pings != 1 {
		t.Fatalf("alarms %v, %d ping(s) naming %s: want it raised once", alarms(w.st.Entities[k]), pings, key)
	}
	// A changed ask (the seat sets slots): read deep once more, then quiet again.
	w.editRaw(k, "body", mustJSON(oldValues))
	if n := round(true); n != 1 {
		t.Fatalf("a changed ask: #7 read deep %d time(s), want 1", n)
	}
	quiet("the changed ask")
	// The PR moves: the mark's deep read (not the ask's) moves the write state, so the bound and its alarm clear,
	// and the same ask fires once more.
	bump(w.gh.prs["acme/widget"][7])
	if n := round(false); n != 1 {
		t.Fatalf("the PR moved: #7 read deep %d time(s), want 1", n)
	}
	if _, ok := w.st.Entities[k].Alarms[key]; ok {
		t.Fatalf("the PR moved: alarms %v; want %s cleared", alarms(w.st.Entities[k]), key)
	}
	if n := round(true); n != 1 {
		t.Fatalf("the same ask after the PR moved: #7 read deep %d time(s), want 1", n)
	}
	quiet("the same ask after the PR moved")
	// The ask goes (unenrolled by removing the key) and comes back the same: the bound and its alarm went with it.
	delete(w.forms[k], "prbody")
	round(false)
	if _, ok := w.st.Entities[k].Alarms[key]; ok {
		t.Fatalf("the ask gone: alarms %v; want %s cleared", alarms(w.st.Entities[k]), key)
	}
	w.editRaw(k, "prbody", mustJSON(map[string]bool{"enrolled": true}))
	if n := round(true); n != 1 {
		t.Fatalf("the ask back: #7 read deep %d time(s), want 1", n)
	}
}

// test-data: testdata/ended-enrolled-cache.json, SHAPE-verbatim of a live gh-cache child form's cache key (a closed
// PR, read 2026-12-04 while the loop ran; its form's prbody was {"enrolled":true}, no PB state): the same fields,
// case, lengths and separators, with the thread ids, head and digest replaced. EBAC_LIVE_FIXTURE=<path> runs the
// same test on the live record itself (kept outside this repo).
//
//go:embed testdata/ended-enrolled-cache.json
var endedCacheFixture []byte

// endedCache is the record the replay reads: the live one at EBAC_LIVE_FIXTURE when set, else the embedded copy.
func endedCache(t *testing.T) []byte {
	t.Helper()
	p := os.Getenv("EBAC_LIVE_FIXTURE")
	if p == "" {
		return endedCacheFixture
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("EBAC_LIVE_FIXTURE: %v", err)
	}
	t.Logf("the live record %s (%d B)", p, len(raw))
	return raw
}

// The ended record (a closed PR, no PB state) under a form enrolled with slots asks no body write.
// RED before #162 (pbPending: no PB state + enrolled = pending, every round).
func TestPB162TheLiveEndedRecordAsksNoBodyWrite(t *testing.T) {
	var c entityCache
	if err := json.Unmarshal(endedCache(t), &c); err != nil {
		t.Fatal(err)
	}
	e := &Entity{Repo: "example/repo"}
	e.setCache(c)
	if e.State != "CLOSED" || e.PB != nil {
		t.Fatalf("fixture: state %q pb %+v, want CLOSED and none", e.State, e.PB)
	}
	fv := readForm(map[string]json.RawMessage{"prbody": json.RawMessage(`{"enrolled":true}`), "body": mustJSON(oldValues)})
	if pbPending(fv, e, map[string]json.RawMessage{"example/repo": pbSchema(t)}) {
		t.Fatal("the live ended record asks a body write: read deep every round")
	}
}

// futileAsk: the same ask its last deep read did not serve is not fired again, value by value of the reasons. RED
// row by row if a clause of futileAsk goes (the reason set, the record, the ask match, the settle).
func TestA162FutileAskCases(t *testing.T) {
	fv := readForm(map[string]json.RawMessage{"prbody": json.RawMessage(`{"enrolled":true}`)})
	ask := formAskHash(fv)
	other := formAskHash(readForm(map[string]json.RawMessage{"prbody": json.RawMessage(`{"enrolled":false}`)}))
	for _, c := range []struct {
		name, reason string
		e            *Entity
		want         bool
	}{
		{"the same ask after a deep read that changed nothing", "pending-write", &Entity{Futile: ask}, true},
		{"a form edit asked again", "form-edit", &Entity{Futile: ask}, true},
		{"an unparseable form asked again", "unparseable", &Entity{Futile: ask}, true},
		{"the form asks something else", "pending-write", &Entity{Futile: other}, false},
		{"no deep read judged futile", "pending-write", &Entity{}, false},
		{"a body edit waiting out its settle", "pending-write", &Entity{Futile: ask, PB: &PBState{Seen: "abc"}}, false},
		{"a seat's ack", "ack", &Entity{Futile: ask}, false},
		{"a praxis edit", "praxis", &Entity{Futile: ask}, false},
		{"no base yet", "no-base", &Entity{Futile: ask}, false},
	} {
		if got := futileAsk(c.e, fv, c.reason); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// #162 review B1: a seat-asked write HELD for the next round (the round's MaxWrites spent) moved nothing by design;
// it is not judged futile, so a later round reads it deep again and writes it. Input: 41 PRs of ours each asked one
// label in the same round: 20 land, 21 wait; the next round 20 land and 1 waits a SECOND time (its form as the
// cache last wrote it, so the same ask). RED if the futile judge does not skip a held entity: that one is gated
// with a futile-redo alarm and its label never lands.
func TestA162AWriteHeldAtTheCapIsNotFutile(t *testing.T) {
	w := newWriteWorld(t, explicitPRs)
	ours := []int{7}
	for n := 10; n <= 49; n++ {
		w.gh.prs["acme/widget"][n] = synthPR(t, n, "our-author", nil, false, 0)
		ours = append(ours, n)
	}
	prs := append([]int{8}, ours...)
	w.c, w.ttl = cfg(t, string(mustJSON(map[string]any{"repos": []string{"acme/widget"}, "rules": []any{map[string]any{"repo": "acme/widget", "prs": prs}}})))
	for i := 0; i < 4; i++ {
		w.round()
	}
	for _, n := range ours {
		if _, ok := w.forms[ChildKey("acme/widget", n)]["gh"]; !ok {
			t.Fatalf("fixture: #%d has no form after the minting rounds", n)
		}
	}
	w.mutations()
	for _, n := range ours {
		w.edit(ChildKey("acme/widget", n), addLabel("needs-review"))
	}
	for i, what := range []string{"the asking round", "the next round"} {
		w.round()
		if m := w.mutations(); len(m) != MaxWrites {
			t.Fatalf("fixture: %s (%d) wrote %d, want the cap %d (some held)", what, i, len(m), MaxWrites)
		}
	}
	for i := 0; i < 3; i++ {
		w.round()
	}
	for _, n := range ours {
		pr := w.gh.prs["acme/widget"][n]
		got := false
		for _, l := range pr.Labels.Nodes {
			got = got || l.Name == "needs-review"
		}
		e := w.st.Entities[ChildKey("acme/widget", n)]
		if !got {
			t.Errorf("#%d: its held label never landed (futile %q, alarms %v)", n, e.Futile, alarms(e))
		}
		if _, ok := e.Alarms[AlarmFutile+".pending-write"]; ok {
			t.Errorf("#%d: a held write raised %s", n, AlarmFutile)
		}
	}
}

// judgeFutile, row by row: an unchanged seat-asked deep read records its ask; a moved one clears the bound; an
// entity not read deep this round and one whose write was held are not judged (review B1). RED row by row if a
// clause of judgeFutile goes.
func TestA162JudgeFutileCases(t *testing.T) {
	now := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)
	stale := &Entity{DeepAt: now, Futile: "old-ask", Alarms: map[string]Alarm{AlarmFutile + ".pending-write": {}}}
	for _, c := range []struct {
		name   string
		deepAt time.Time
		moved  bool
		held   bool
		want   string // Entity.Futile after
	}{
		{"read deep, nothing moved: the ask is recorded", now, false, false, "ask"},
		{"read deep, its write state moved: the bound clears", now, true, false, ""},
		{"not read deep this round: not judged", now.Add(-time.Minute), false, false, "old-ask"},
		{"its write was held for the next round: not judged", now, false, true, "old-ask"},
	} {
		e := *stale
		e.DeepAt, e.Alarms = c.deepAt, map[string]Alarm{AlarmFutile + ".pending-write": {}}
		before := writeState(&e)
		if c.moved {
			e.Tries = map[string]int{"labels": 1}
		}
		judgeFutile(map[string]futileProbe{"k": {ask: "ask", before: before}}, map[string]*Entity{"k": &e}, now, map[string]bool{"k": c.held})
		if e.Futile != c.want {
			t.Errorf("%s: futile %q, want %q", c.name, e.Futile, c.want)
		}
		if _, alarmed := e.Alarms[AlarmFutile+".pending-write"]; alarmed != (c.want != "") {
			t.Errorf("%s: futile-redo alarm standing %v, want %v", c.name, alarmed, c.want != "")
		}
	}
}

// A comment create that waits for the next round is recorded as held (review B1): the in-flight bytes are full, the
// round's write cap is reached at the post, or the adopt listing is inconclusive. RED if any of the holds goes.
func TestA162CommentCreatesThatWaitAreHeld(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	t.Run("in-flight bytes full", func(t *testing.T) {
		gh, e := &createGH{}, &Entity{}
		p := Pass{Reviewers: testRV, Now: t0, Auth: scopeAuth("example/repo")}
		sy := &syncer{ctx: context.Background(), gh: gh, p: p, now: t0, logf: func(string, ...any) {}, children: map[string]string{"repo-pr-7": "@000000e1"},
			inflight: MaxInFlightBytes - 10}
		sy.comments("repo-pr-7", e, model.GHEntity{Repo: "example/repo", Kind: "pr", N: 7, Author: "ours"}, "PR_00000007", readWant(json.RawMessage(wantOne)))
		if e.CommentNew["c1"] != nil || !sy.held["repo-pr-7"] {
			t.Fatalf("recorded %+v, held %v: want not recorded and held", e.CommentNew["c1"], sy.held)
		}
	})
	t.Run("the round's write cap reached at the post", func(t *testing.T) {
		gh, e := &createGH{}, &Entity{}
		commentRound(gh, e, wantOne, t0)
		if cn := e.CommentNew["c1"]; cn == nil || cn.State != "creating" {
			t.Fatalf("fixture: the first round recorded %+v, want creating", cn)
		}
		p := Pass{Reviewers: testRV, Now: t0.Add(time.Minute), Auth: scopeAuth("example/repo"), Ours: "ours"}
		sy := &syncer{ctx: context.Background(), gh: gh, p: p, now: p.Now, logf: func(string, ...any) {}, children: map[string]string{"repo-pr-7": "@000000e1"},
			writes: MaxWrites}
		sy.comments("repo-pr-7", e, model.GHEntity{Repo: "example/repo", Kind: "pr", N: 7, Author: "ours"}, "PR_00000007", readWant(json.RawMessage(wantOne)))
		if len(gh.mutations) != 0 || !sy.held["repo-pr-7"] {
			t.Fatalf("mutations %v, held %v: want nothing posted and held", gh.mutations, sy.held)
		}
	})
	t.Run("adopt listing inconclusive", func(t *testing.T) {
		gh, e := &createGH{}, &Entity{}
		commentRound(gh, e, wantOne, t0)
		if cn := e.CommentNew["c1"]; cn == nil || cn.State != "creating" {
			t.Fatalf("fixture: the first round recorded %+v, want creating", cn)
		}
		gh.partial = true
		_, _, sy := commentRound(gh, e, wantOne, t0.Add(time.Minute))
		if len(gh.mutations) != 0 || !sy.held["repo-pr-7"] {
			t.Fatalf("mutations %v, held %v: want nothing posted and held", gh.mutations, sy.held)
		}
	})
}

// #162 review r2 B1': a PR's field writes that wait for the next round with the round's budget NOT spent are
// recorded as held: two writes asked with one left (the counter stays below the cap), or the PR's node id not read.
// RED if the hold in that branch goes (such a PR is judged futile and never retried).
func TestA162AFieldWriteThatWaitsIsHeld(t *testing.T) {
	for _, c := range []struct {
		name   string
		writes int
		id     string
	}{
		{"two label writes with one left in the round", MaxWrites - 1, "PR_00000007"},
		{"the PR's node id not read", 0, ""},
	} {
		gh := &commentGH{t: t, comments: map[string]*fakeComment{}}
		G := GH{Number: 7, Author: "ours"}
		b := baseOf(&G)
		e := &Entity{Repo: "example/repo", N: 7, Base: &b}
		F := G
		F.Labels = []string{"area:core", "blocked"}
		fv := readForm(map[string]json.RawMessage{"gh": mustJSON(F)})
		s := &syncer{ctx: context.Background(), gh: gh, now: time.Unix(1794000000, 0), logf: func(string, ...any) {}, writes: c.writes,
			p: Pass{Reviewers: testRV, Config: &Config{}, Ours: "ours", Maintainer: "@maint", Auth: func(ent model.GHEntity, field string) string {
				w := &model.Critic{Write: true, GHWrite: &model.GHWrite{Scope: model.GHScope{Repos: []string{"example/repo"}, Authors: []string{"ours"}}, Fields: []string{model.FieldLabels}}}
				return model.AuthorizeGHWrite(w, ent, field)
			}}}
		s.entity("k", e, &PR{ID: c.id, Number: 7}, G, fv)
		if len(gh.mutations) != 0 || !s.held["k"] {
			t.Errorf("%s: mutations %v, held %v: want nothing written and k held", c.name, gh.mutations, s.held)
		}
	}
}

// Our comment edits that wait at the round's write cap are recorded as held (#162 review B1). RED if that hold goes.
func TestA162CommentEditsThatWaitAreHeld(t *testing.T) {
	r := newCommentRig(t)
	r.writes = MaxWrites
	r.round(func(f *GH) { setBody(f, "IC_00000001", "second take") })
	if len(r.gh.mutations) != 0 || !r.held["k"] {
		t.Fatalf("mutations %v, held %v: want nothing written and k held", r.gh.mutations, r.held)
	}
}
