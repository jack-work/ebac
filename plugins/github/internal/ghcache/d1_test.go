package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gluck/ebac/internal/poll"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// #71gg D1 (design item71gg-DESIGN.md, 12-03): the shared state (runtime.gh_cache) was 130.8 KB of its 128 KB
// bound at 101 entities, so a create of ours waited with no form; per entity it held the PR body base (7 enrolled
// PRs, ~3.7 KB each), the comment-hash base, the long threads' ours, alarms and over-bound detail, the full mark.
// The state is now an INDEX; the rest is each entity form's cache key. Fixtures are synthetic (acme/widget).

// d1Heavy gives entity n a production-shaped bookkeeping: a full mark, a base of 5 comment hashes and 3 labels, an
// alarm on every third, a PR body base on the enrolled ones (~3.7 KB) and the long threads' ours on the heavy ones.
func d1Heavy(e *Entity, n int, enrolled, heavy bool, now time.Time) {
	e.Mark = Mark{Head: fmt.Sprintf("%040x", n), UpdatedAt: "2026-12-03T15:00:00Z", State: "OPEN", Rollup: "SUCCESS", Mergeable: "MERGEABLE",
		MergeState: "CLEAN", Checks: "0123456789ab"}
	e.State, e.DeepAt, e.Digest, e.RO, e.Epoch = "OPEN", now.Add(-time.Hour), hash12(fmt.Sprint("digest", n)), hash12(fmt.Sprint("ro", n)), DeepEpoch
	e.Base = &Base{Labels: []string{"area:core", "needs-review", "effort"}, Comments: map[string]string{}}
	for j := 0; j < 5; j++ {
		e.Base.Comments[fmt.Sprintf("IC_kwSYNTH%06d%02d", n, j)] = hash12(fmt.Sprint(n, j))
	}
	if n%3 == 0 {
		e.Alarms = map[string]Alarm{"conflict.labels": {At: now.Format(time.RFC3339), Detail: strings.Repeat("a seat's label edit and GitHub's moved apart ", 6)}}
	}
	if enrolled {
		e.PB = &PBState{Base: json.RawMessage(fmt.Sprintf(`{"summary":%q,"tests":%q,"risk":%q}`, strings.Repeat("s", 1800), strings.Repeat("t", 1200), strings.Repeat("r", 600))),
			Body: hash12(fmt.Sprint("body", n))}
	}
	if heavy {
		e.OursThreads = map[string]OursThread{}
		for j := 0; j < 8; j++ {
			e.OursThreads[fmt.Sprintf("PRRT_kwSYNTH%06d%02d", n, j)] = OursThread{N: 40, Comments: map[string]CachedComment{
				fmt.Sprintf("PRRC_kwSYNTH%06d%02d", n, j): {Author: "our-author", Body: strings.Repeat("b", 250), UpdatedAt: "2026-12-03T14:00:00Z"}}}
		}
	}
}

// d1State is prs open PRs and issues issues of ours, every one with its bookkeeping; 7 PRs enrolled, 2 heavy.
func d1State(prs, issues int, now time.Time) State {
	st := State{Entities: map[string]*Entity{}, OurIssues: map[string]Ref{}, SearchAt: now}
	for i := 0; i < prs; i++ {
		n := 140000 + i
		e := &Entity{Repo: capRepo, N: n, Tier: "hot", Since: now.Add(-48 * time.Hour), Seen: now.Add(-time.Minute), MarkAt: now.Add(-time.Minute)}
		d1Heavy(e, n, i < 7, i >= 7 && i < 9, now)
		st.Entities[ChildKey(capRepo, n)] = e
	}
	for i := 0; i < issues; i++ {
		n := 150000 + i
		e := &Entity{Kind: KindIssue, Repo: capRepo, N: n, Tier: "hot", Since: now.Add(-48 * time.Hour), Seen: now.Add(-time.Minute), MarkAt: now.Add(-time.Minute)}
		d1Heavy(e, n, false, false, now)
		e.PraxisBody, e.PraxisSeen, e.PraxisTitle, e.Render = hash12(fmt.Sprint("pb", n)), hash12(fmt.Sprint("ps", n)), hash12(fmt.Sprint("pt", n)), RenderEpoch
		k := IssueKey(capRepo, n)
		st.Entities[k] = e
		st.OurIssues[k] = Ref{Repo: capRepo, N: n, Issue: true}
	}
	return st
}

// d1Legacy is st as the state before #71gg D1 held it: every entity whole.
func d1Legacy(t *testing.T, st State) []byte {
	t.Helper()
	type whole Entity
	ents := map[string]*whole{}
	for k, e := range st.Entities {
		ents[k] = (*whole)(e)
	}
	raw, err := json.Marshal(map[string]any{"entities": ents, "our_issues": st.OurIssues, "search_at": st.SearchAt})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// RED (today's code) if the shared state carries the entities' bookkeeping: 150 PRs + 100 issues (7 enrolled
// bodies, 2 heavy threads) marshal past MaxState. GREEN: an index, <= 40 KB, none of pb, base, ours_threads,
// alarms, the full mark in it.
func TestTheSharedStateIsAnIndexAtOneHundredFiftyPRsAndOneHundredIssues(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	st := d1State(150, 100, now)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("state %d B at 150 PRs + 100 issues (today's bound %d B)", len(raw), MaxState)
	if len(raw) > 40*1024 {
		t.Fatalf("state %d B, want <= %d B (design D1: an index)", len(raw), 40*1024)
	}
	for _, key := range []string{`"pb"`, `"base"`, `"ours_threads"`, `"alarms"`, `"mergeable"`, `"checks"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("the state carries %s: an entity's bookkeeping is its form's", key)
		}
	}
}

// d1World is n held entities (prs PRs, the rest issues of ours) whose state was written before #71gg D1, and the
// forms the core holds for them (read each round, nothing on them yet).
type d1World struct {
	gh    *fakeGH
	st    json.RawMessage // the state as the core keeps it: through JSON
	kids  map[string]string
	owned map[string]map[string]json.RawMessage
	want  State // the fixture, in memory: what each entity's cache must hold
	cfg   *Config
	// keepBack: a guarded write (Expect) for these keys is kept back by a seat's edit; the core stops landing there.
	keepBack map[string]bool
	landed   int
}

func newD1World(t *testing.T, prs, issues int, now time.Time) *d1World {
	t.Helper()
	w := &d1World{gh: &fakeGH{t: t, failLand: -1, children: map[string]string{}, prs: map[string]map[int]*PR{}}, kids: map[string]string{},
		owned: map[string]map[string]json.RawMessage{}, want: d1State(prs, issues, now)}
	w.st = d1Legacy(t, w.want)
	w.landed = 0
	for k := range w.want.Entities {
		w.kids[k] = "@" + k
		w.owned[k] = map[string]json.RawMessage{}
	}
	w.cfg, _ = cfg(t, fmt.Sprintf(`{"repos":[%q],"max":100,"rules":[{"repo":%q,"author":["our-author"]}]}`, capRepo, capRepo))
	return w
}

// round runs one round as the core does: the state through JSON, every write landed in order onto the forms.
func (w *d1World) round(t *testing.T, now time.Time) Result {
	t.Helper()
	var prev State
	if err := json.Unmarshal(w.st, &prev); err != nil {
		t.Fatal(err)
	}
	r, err := Run(context.Background(), w.gh, prev, Pass{Config: w.cfg, ClosedTTL: 24 * time.Hour, Now: now, Children: maps.Clone(w.kids),
		Owned: w.owned, Landed: w.landed, Critic: "ghc", Maintainer: "@maint"})
	if err != nil {
		t.Fatal(err)
	}
	w.landed = 0
	for _, f := range r.Forms {
		if w.keepBack[f.Key] && (len(f.Expect) > 0 || len(f.ExpectAbsent) > 0) {
			break // kept back: it and every write after it do not land
		}
		for k, v := range f.Set {
			w.owned[f.Key][k] = storeReencode(v)
		}
		w.landed++
	}
	if w.st, err = json.Marshal(r.State); err != nil {
		t.Fatal(err)
	}
	return r
}

func cacheOf(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("cache %s: %v", raw, err)
	}
	return m
}

// RED (today's code) if the migration round writes no entity's bookkeeping to its form. GREEN: round N (the state
// as written before D1) writes each entity's cache to its form, ahead of every other write; its pb, base and
// ours_threads byte-identical to the state's; round N+1's state holds none of them and reads each back from the
// form, whole: nothing is cut, nothing alarmed, nothing written again.
func TestTheMigrationRoundMovesEachEntitysBookkeepingToItsForm(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	w := newD1World(t, 90, 10, now)
	r := w.round(t, now)
	for k, e := range w.want.Entities {
		c := w.owned[k]["cache"]
		if c == nil {
			t.Fatalf("%s: no cache written to its form: log %s", k, strings.Join(r.Log, "\n"))
		}
		got := cacheOf(t, c)
		for key, v := range map[string]any{"pb": e.PB, "base": e.Base, "ours_threads": e.OursThreads, "alarms": e.Alarms, "mark": e.Mark} {
			wantRaw := mustJSON(v)
			if string(wantRaw) == "null" || string(wantRaw) == "{}" {
				continue
			}
			if string(storeReencode(got[key])) != string(storeReencode(wantRaw)) { // the same JSON value (the store sorts keys)
				t.Fatalf("%s cache.%s = %s, want %s", k, key, got[key], wantRaw)
			}
		}
	}
	for i, f := range r.Forms {
		if _, isCache := f.Set["cache"]; !isCache && i < len(w.want.Entities) {
			t.Fatalf("write %d (%s) before the last cache write: cache writes go first (no other write may keep them back)", i, f.Key)
		}
	}
	if s := string(w.st); !strings.Contains(s, `"base"`) {
		t.Fatalf("after the migration round the state no longer carries the bookkeeping its forms are not yet seen to hold (%d B)", len(w.st))
	}
	r = w.round(t, now.Add(time.Minute))
	if s := string(w.st); strings.Contains(s, `"pb"`) || strings.Contains(s, `"base"`) || strings.Contains(s, `"ours_threads"`) {
		t.Fatalf("read back, the state still carries bookkeeping (%d B)", len(w.st))
	}
	for _, f := range r.Forms {
		if _, isCache := f.Set["cache"]; isCache {
			t.Fatalf("round N+1 wrote %s's cache again (nothing moved)", f.Key)
		}
	}
	for k, e := range w.want.Entities {
		got := r.State.Entities[k]
		if got == nil {
			t.Fatalf("%s dropped", k)
		}
		for key, pair := range map[string][2]any{"pb": {e.PB, got.PB}, "base": {e.Base, got.Base}, "ours_threads": {e.OursThreads, got.OursThreads}, "alarms": {e.Alarms, got.Alarms}} {
			if a, b := string(mustJSON(pair[0])), string(mustJSON(pair[1])); a != b {
				t.Fatalf("%s %s read back %s, want %s", k, key, b, a)
			}
		}
		if _, lost := got.Alarms[AlarmCacheLost+".cache"]; lost {
			t.Fatalf("%s: cache-lost alarm on a cache read back whole", k)
		}
	}
	d5 := ""
	for _, l := range r.Log {
		if strings.HasPrefix(l, "state ") {
			d5 = l
		}
	}
	if !strings.HasSuffix(d5, "/131072 B, children 100/100") { // D5: the state, and the forms after this reply
		t.Fatalf("D5 line %q, want state <n>/131072 B, children 100/100", d5)
	}
	t.Logf("state after migration: %d B for %d entities", len(w.st), len(w.want.Entities))
}

// RED (today's code) if a form whose cache is not the one written (a seat's edit, a form minted again) is believed:
// GREEN: that entity's bookkeeping is dropped (its base agreed again from GitHub) with a cache-lost alarm; every
// other entity reads back whole.
func TestACacheThatIsNotTheOneWrittenIsALossNeverAnInput(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	w := newD1World(t, 9, 1, now)
	w.round(t, now)
	w.round(t, now.Add(time.Minute)) // read back: the state keeps the index only from here
	k := ChildKey(capRepo, 140003)
	w.owned[k]["cache"] = json.RawMessage(`{"base":{"labels":["forged"],"draft":false},"mark":{"head":"","updated_at":"","state":""}}`)
	r := w.round(t, now.Add(2*time.Minute))
	e := r.State.Entities[k]
	if e == nil || e.Base != nil && slices.Contains(e.Base.Labels, "forged") {
		t.Fatalf("%s took the edited cache as its base: %+v", k, e)
	}
	if _, ok := e.Alarms[AlarmCacheLost+".cache"]; !ok {
		t.Fatalf("%s: no cache-lost alarm (alarms %v; log %s)", k, e.Alarms, strings.Join(r.Log, "\n"))
	}
	other := r.State.Entities[ChildKey(capRepo, 140004)]
	if other == nil || other.Base == nil || len(other.Base.Comments) != 5 {
		t.Fatalf("another entity lost its base: %+v", other)
	}
}

// RED (today's code) if an issue of ours archived for a PR of ours leaves its praxis in the state, or comes back
// minted bare (a praxis write) instead of unarchived. GREEN: archived whole (retire with keep, no praxis copy in the
// state), left alone while unmoved, unarchived the round it moves (no other write for it that round), tracked again
// the round after with its form's praxis untouched (no write of praxis in any round) and its cache read back.
func TestAnIdleIssueOfOursIsArchivedWholeAndUnarchivedWhenItMoves(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	k := IssueKey(capRepo, 501)
	id := w.kids[k]
	praxisWrites := 0
	run := func(at time.Time) Result {
		r := w.run(t, at, false)
		for _, f := range r.Forms {
			if _, ok := f.Set["praxis"]; ok && f.Key == k {
				praxisWrites++
			}
		}
		return r
	}
	r := run(now)
	if a, ok := w.archived[k]; !ok || a.ID != id {
		t.Fatalf("#501 not archived kept (archived %v): retires %v, log %s", w.archived, retires(r), evLog(r))
	}
	if s := string(mustJSON(w.st)); strings.Contains(s, "outcome 501") {
		t.Fatalf("the state carries #501's praxis: %d B", len(s))
	}
	held := w.owned[k]
	delete(w.owned, k) // archived: the core reads it no more
	r = run(now.Add(30 * time.Minute))
	for _, f := range r.Forms {
		if f.Key == k {
			t.Fatalf("unmoved, #501 was written: %+v", f)
		}
	}
	w.gh.fakeGH.issues[capRepo][501].UpdatedAt = "2026-12-02T03:40:00Z" // a comment, an edit
	r = run(now.Add(60 * time.Minute))
	var mine []plugin.FormWrite
	for _, f := range r.Forms {
		if f.Key == k {
			mine = append(mine, f)
		}
	}
	if len(mine) != 1 || !mine[0].Unarchive {
		t.Fatalf("moved, #501's writes %+v, want exactly one unarchive: log %s", mine, evLog(r))
	}
	if w.kids[k] != id {
		t.Fatalf("#501 back as %q, want its own form %s", w.kids[k], id)
	}
	w.owned[k] = held // live again: the core reads it, every key as it was
	r = run(now.Add(90 * time.Minute))
	if e := w.st.Entities[k]; e == nil {
		t.Fatalf("#501 not tracked again once its form is live: log %s", evLog(r))
	}
	if w.st.IdleIssues[k] != nil {
		t.Fatalf("#501's idle record stays after it is tracked again")
	}
	if praxisWrites != 0 || string(w.owned[k]["praxis"]) != evPraxis(501) {
		t.Fatalf("praxis writes %d, form praxis %s: want none, %s byte for byte", praxisWrites, w.owned[k]["praxis"], evPraxis(501))
	}
}

// RED if a moved idle issue is unarchived at a full cap (review I3, kept by D1): with every held PR protected, it
// stays idle and archived.
func TestAMovedIdleIssueAtAFullCapStaysArchived(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	k := IssueKey(capRepo, 501)
	w.run(t, now, false)
	delete(w.owned, k)
	for _, e := range w.st.Entities {
		if e.Kind != KindIssue {
			e.Alarms = map[string]Alarm{"conflict.body": {At: "t", Detail: "d"}}
		} else {
			e.Redo = true
		}
	}
	w.gh.fakeGH.issues[capRepo][501].UpdatedAt = "2026-12-02T03:40:00Z"
	r := w.run(t, now.Add(30*time.Minute), false)
	for _, f := range r.Forms {
		if f.Key == k {
			t.Fatalf("at a full cap #501 was written: %+v (log %s)", f, evLog(r))
		}
	}
	if ii := w.st.IdleIssues[k]; ii == nil || ii.Back {
		t.Fatalf("idle record %+v, want #501 still idle", ii)
	}
	if _, ok := w.archived[k]; !ok {
		t.Fatalf("#501 no longer archived")
	}
}

func idleLeaseAlarm(w *capWorld, k string) any {
	al, _ := w.reg["alarm"].(map[string]any)
	m, _ := al["idle-lease"].(map[string]any) // literal oracle
	return m[k]
}

// RED (today's code) if an idle issue's archived form lapses with its praxis unannounced (strategist 12-03: alarm,
// never lose praxis silently). GREEN: under 12 h to its lease end, a named idle-lease alarm on the register; more
// than 12 h left, none; lapsed (the core no longer keeps it), a named alarm and the record forgotten.
func TestAnIdleIssueAlarmsBeforeItsArchivedFormLapses(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	k := IssueKey(capRepo, 501)
	for _, c := range []struct {
		name   string
		left   time.Duration // the archived form's lease left at the round; 0: the core no longer keeps it
		alarm  bool
		forget bool
	}{{"13 h left", 13 * time.Hour, false, false}, {"11 h left", 11 * time.Hour, true, false}, {"lapsed", 0, true, true}} {
		t.Run(c.name, func(t *testing.T) {
			w := evWorld(t, now, evOurs)
			w.run(t, now, false)
			delete(w.owned, k)
			if w.archived[k].ID == "" {
				t.Fatalf("#501 not archived kept (archived %v)", w.archived)
			}
			at := now.Add(time.Hour)
			if c.left == 0 {
				delete(w.archived, k)
			} else {
				a := w.archived[k]
				a.Until = at.Add(c.left)
				w.archived[k] = a
			}
			w.run(t, at, false)
			if got := idleLeaseAlarm(w, k) != nil; got != c.alarm {
				t.Fatalf("idle-lease alarm %v, want %v: register %v", got, c.alarm, w.reg)
			}
			if forgot := w.st.IdleIssues[k] == nil; forgot != c.forget {
				t.Fatalf("record forgotten %v, want %v", forgot, c.forget)
			}
		})
	}
}

// RED (today's code) if a record written before #71gg D1 (its praxis only in the state) waits for its issue to move
// (its archived form may lapse first, the praxis with it). GREEN: the migration enrols it at once and writes its
// praxis ONCE, byte for byte, into the write that mints its new form (expect-absent praxis); the round after reads
// the form with it: the record goes, praxis is not written again.
func TestALegacyIdleRecordIsEnrolledAtOnceWithItsPraxisWrittenOnce(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	w.run(t, now, false) // #501 archived (D1)
	k := IssueKey(capRepo, 777)
	w.gh.fakeGH.issues[capRepo][777] = synthIssue(777, evOurs, "b")
	px := json.RawMessage(evPraxis(777))
	w.st.IdleIssues[k] = &IdleIssue{Ref: Ref{Repo: capRepo, N: 777, Issue: true}, UpdatedAt: "2026-11-20T04:00:00Z", At: now.Add(-24 * time.Hour),
		Praxis: px, PraxisSeen: hash12(evPraxis(777)), Render: RenderEpoch}
	writes := 0
	for i := 0; i < 3; i++ {
		r := w.run(t, now.Add(time.Duration(i+1)*30*time.Minute), false)
		for _, f := range r.Forms {
			if v, ok := f.Set["praxis"]; ok && f.Key == k {
				writes++
				if string(v) != string(px) || !slices.Contains(f.ExpectAbsent, "praxis") {
					t.Fatalf("praxis write %s expect-absent %v, want %s byte for byte, expect-absent praxis", v, f.ExpectAbsent, px)
				}
			}
		}
	}
	if writes != 1 {
		t.Fatalf("praxis written %d times, want exactly once: idle %v", writes, w.st.IdleIssues[k])
	}
	if w.st.IdleIssues[k] != nil {
		t.Fatalf("the form carries its praxis, yet the legacy record stays")
	}
	if _, ok := w.kids[k]; !ok {
		t.Fatalf("#777 not tracked")
	}
}

// The core's side (#71gg D1): a keep needs a retire; an unarchive writes nothing else, of a kept child only, never a
// live one; it counts against MaxChildren.
func TestTheCoreValidatesKeepAndUnarchive(t *testing.T) {
	kids := map[string]string{"aether-pr-1": "@a"}
	c := ghcCritic(kids)
	c.Runtime.ArchivedChildren = map[string]model.ArchivedChild{"aether-issue-9": {ID: "@z", Until: time.Now().Add(time.Hour)}}
	ok := []plugin.FormWrite{{Key: "aether-pr-1", Retire: true, Keep: true}, {Key: "aether-issue-9", Unarchive: true}}
	if err := validateFor(c, ok); err != nil {
		t.Fatalf("valid keep and unarchive refused: %v", err)
	}
	for name, fw := range map[string]plugin.FormWrite{
		"keep without retire":   {Key: "aether-pr-1", Keep: true, Set: map[string]json.RawMessage{"gh": json.RawMessage(`{}`)}},
		"unarchive with a set":  {Key: "aether-issue-9", Unarchive: true, Set: map[string]json.RawMessage{"gh": json.RawMessage(`{}`)}},
		"unarchive of a live":   {Key: "aether-pr-1", Unarchive: true},
		"unarchive never kept":  {Key: "aether-issue-8", Unarchive: true},
		"unarchive and retire":  {Key: "aether-issue-9", Unarchive: true, Retire: true},
		"unarchive with expect": {Key: "aether-issue-9", Unarchive: true, ExpectAbsent: []string{"praxis"}},
	} {
		if err := validateFor(c, []plugin.FormWrite{fw}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	full := map[string]string{}
	for i := 0; i < model.MaxChildren; i++ {
		full[fmt.Sprintf("aether-pr-%d", i)] = "@x"
	}
	c = ghcCritic(full)
	c.Runtime.ArchivedChildren = map[string]model.ArchivedChild{"aether-issue-9": {ID: "@z"}}
	if err := validateFor(c, []plugin.FormWrite{{Key: "aether-issue-9", Unarchive: true}}); err == nil || !strings.Contains(err.Error(), "child forms after this round") {
		t.Fatalf("an unarchive past MaxChildren: %v", err)
	}
}

func validateFor(c *model.Critic, fws []plugin.FormWrite) error {
	return poll.ValidateForms(c, &plugin.Reply{Forms: fws})
}

// The over-bound.state episodes of the cut before #71gg D1 end as before (#71bb2): an entity read deep since its
// cut has its hashes back and leaves, once; one not read since stays over.
func TestAStateEpisodeEndsOnceItsEntityIsReadDeepSinceItsCut(t *testing.T) {
	sy := &syncer{now: t0, logf: func(string, ...any) {}, p: Pass{Maintainer: "@maint"}}
	read, unread := &Entity{DeepAt: t0}, &Entity{DeepAt: t0}
	sy.overEnter("read", read, "state", "cut")
	sy.overEnter("unread", unread, "state", "cut")
	sy.now, read.DeepAt = t0.Add(HotEvery), t0.Add(HotEvery)
	r := &Result{State: State{Entities: map[string]*Entity{"read": read, "unread": unread}}}
	boundState(r, sy)
	if read.Over != nil || unread.Over["state"] == nil {
		t.Fatalf("read over %v, unread over %v: want the read one left, the unread one over", read.Over, unread.Over)
	}
	if n := len(sy.cleared); n != 1 {
		t.Fatalf("%d cleared pings, want 1", n)
	}
}

// RED if an entity whose form the core holds but did not read this round (a read failure) is read deep, written or
// lands its pending agreement: its cache is unknown, and a write would put an empty one over the real one. GREEN: cold
// (named in the log), no read of it, no write of it, its index line (pending agreement and cache hash) unchanged; the
// round after (read again) it reads back whole.
func TestAnEntityWhoseFormWasNotReadIsNeitherReadDeepNorWritten(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	w := newD1World(t, 3, 0, now)
	w.round(t, now)
	n := 140001
	k := ChildKey(capRepo, n)
	pr := synthPR(t, n, "our-author", nil, false, 0)
	w.gh.prs[capRepo] = map[int]*PR{n: pr} // its head moved: read deep and written, an agreement pending
	w.round(t, now.Add(time.Minute))
	var before State
	if err := json.Unmarshal(w.st, &before); err != nil {
		t.Fatal(err)
	}
	if before.Entities[k].Pend == nil {
		t.Fatalf("fixture: no agreement pending for %s after its deep write", k)
	}
	pr.Head = strings.Repeat("e", 40) // moved again: a read form would be read deep now
	held := w.owned[k]
	delete(w.owned, k) // the core could not read it
	calls := len(w.gh.calls)
	r := w.round(t, now.Add(2*time.Minute))
	for _, f := range r.Forms {
		if f.Key == k {
			t.Fatalf("cold %s was written: %+v", k, f)
		}
	}
	if len(w.gh.calls) != calls {
		t.Fatalf("%d GraphQL call(s) in a round whose only moved entity is cold: %v", len(w.gh.calls)-calls, w.gh.calls[calls:])
	}
	var after State
	if err := json.Unmarshal(w.st, &after); err != nil {
		t.Fatal(err)
	}
	if got := after.Entities[k]; got.CacheHash != before.Entities[k].CacheHash || got.CacheHash == "" ||
		string(mustJSON(got.Pend)) != string(mustJSON(before.Entities[k].Pend)) {
		t.Fatalf("cold %s's index line moved: cache %q pend %s, want %q and %s", k, got.CacheHash, mustJSON(got.Pend),
			before.Entities[k].CacheHash, mustJSON(before.Entities[k].Pend))
	}
	if !strings.Contains(strings.Join(r.Log, "\n"), k+": its form was not read this round: cold") {
		t.Fatalf("no cold line: %s", strings.Join(r.Log, "\n"))
	}
	w.owned[k] = held
	r = w.round(t, now.Add(3*time.Minute))
	if e := r.State.Entities[k]; e == nil || e.Base == nil {
		t.Fatalf("read again, %s does not read back with a base: %+v", k, e)
	}
}

// storeReencode is a form key as the core reads it back: figaro's snapshot, encoded again (internal/form
// ReadForm: json.Marshal of the decoded snapshot: object keys sorted). #71gg D1 review B1: the plugin's own bytes
// are never what it reads back.
func storeReencode(raw json.RawMessage) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	b, _ := json.Marshal(v)
	return b
}

// Review B1 (71ggd1, 12-03): the core reads a form key back re-encoded (keys sorted), never the plugin's own bytes.
// RED on 3ef4d60d: every entity is cache-lost every round. GREEN: read back three rounds running, nothing lost,
// nothing written again.
func TestACacheReadBackReEncodedByTheFormStoreIsTheOneWritten(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	w := newD1World(t, 4, 1, now)
	w.round(t, now)
	for i := 1; i <= 2; i++ {
		r := w.round(t, now.Add(time.Duration(i)*time.Minute))
		if l := strings.Join(r.Log, "\n"); strings.Contains(l, "cache lost") {
			t.Fatalf("round %d: %s", i+1, l)
		}
		for _, f := range r.Forms {
			if _, ok := f.Set["cache"]; ok {
				t.Fatalf("round %d wrote %s's cache again (nothing moved)", i+1, f.Key)
			}
		}
	}
}

// Review B2: the migration round's caches are never kept back with a seat's edit. One entity, read deep in the
// migration round (its head moved), has its gh write kept back; the core stops there. RED on 3ef4d60d: its cache went
// with that write and the state no longer holds it: lost. GREEN: every cache read back the round after, its base the
// state's.
func TestAMigrationWithAKeptBackWriteLosesNoCache(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	w := newD1World(t, 5, 0, now)
	n := 140002
	k := ChildKey(capRepo, n)
	w.gh.prs[capRepo] = map[int]*PR{n: synthPR(t, n, "our-author", nil, false, 0)}
	w.owned[k]["gh"] = json.RawMessage(`{"kind":"pr","number":140002}`) // a form with gh: its write is guarded
	w.keepBack = map[string]bool{k: true}
	w.round(t, now)
	w.keepBack = nil
	r := w.round(t, now.Add(time.Minute))
	if l := strings.Join(r.Log, "\n"); strings.Contains(l, "cache lost") {
		t.Fatalf("after a kept-back migration write: %s", l)
	}
	for key, e := range w.want.Entities {
		got := r.State.Entities[key]
		if got == nil || got.Base == nil || string(mustJSON(got.Base.Comments)) != string(mustJSON(e.Base.Comments)) {
			t.Fatalf("%s: base %+v, want the state's %+v", key, got, e.Base)
		}
	}
}

// Review B3: an archive that does not land (a write before it kept back) leaves the form live; the next round archives
// it again (keep), never takes it as lapsed. RED on 3ef4d60d: alarmed lapsed, its record forgotten, retired without
// keep (its praxis would lapse with it).
func TestAnArchiveThatDoesNotLandIsArchivedAgainNeverForgotten(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := evWorld(t, now, evOurs)
	k := IssueKey(capRepo, 501)
	w.dropRetire = map[string]bool{k: true}
	w.run(t, now, false)
	if _, still := w.kids[k]; !still {
		t.Fatalf("fixture: #501's archive landed")
	}
	w.dropRetire = nil
	r := w.run(t, now.Add(30*time.Minute), false)
	var got []plugin.FormWrite
	for _, f := range r.Forms {
		if f.Key == k && f.Retire {
			got = append(got, f)
		}
	}
	if len(got) != 1 || !got[0].Keep {
		t.Fatalf("#501's retire %+v, want one with keep: log %s", got, evLog(r))
	}
	if w.st.IdleIssues[k] == nil || idleLeaseAlarm(w, k) != nil {
		t.Fatalf("record %v, alarm %v: want the record kept, no lapse alarm", w.st.IdleIssues[k], idleLeaseAlarm(w, k))
	}
}

// Review B4: a write kept back, then a round the core cannot read the form, then a read. RED on 3ef4d60d: the cold
// round cleared what was kept for the kept-back write, so the read round takes the form's cache as lost, and the
// seat's cancellation is never written. GREEN: the cancellation is written (as with no cold round between).
func TestAKeptBackWriteThenAColdRoundStillWritesTheCancellation(t *testing.T) {
	w := newWriteWorld(t, explicitPRs)
	k := "widget-pr-7"
	w.edit(k, addLabel("needs-review"))
	w.moveAt = k
	w.moveFn = func() {
		w.edit(k, func(g map[string]any) { g["labels"] = []any{"area:core"} }) // cancelled before landing
	}
	w.round()
	if m := w.mutations(); len(m) != 1 || w.gh.landed != 0 {
		t.Fatalf("round 1: mutations %q landed %d", m, w.gh.landed)
	}
	w.unread = map[string]bool{k: true}
	r := w.round()
	if m := w.mutations(); len(m) != 0 {
		t.Fatalf("cold round: mutations %q, want none", m)
	}
	for _, f := range r.Forms {
		if f.Key == k {
			t.Fatalf("cold round wrote %s: %+v", k, f)
		}
	}
	w.round()
	want := []string{`mutation{removeLabelsFromLabelable(input:{labelableId:"PR_7",labelIds:["` + labelID("needs-review") + `"]}){clientMutationId}}`}
	if m := w.mutations(); !slices.Equal(m, want) {
		t.Fatalf("read again: mutations %q, want the cancellation written", m)
	}
}

// Review B5: our PR body write reached GitHub, its form write was kept back. RED on 3ef4d60d: the round after takes
// the body bookkeeping from the cache before it (our own body reads as edited on GitHub: a false conflict). GREEN:
// the bookkeeping our write left.
func TestOurBodyWriteSurvivesItsFormWriteKeptBack(t *testing.T) {
	k := ChildKey(capRepo, 7)
	kids := map[string]string{k: "@" + k}
	old := &Entity{Repo: capRepo, N: 7, Base: &Base{Labels: []string{}}, PB: &PBState{Base: json.RawMessage(`{"risk":"none"}`), Body: "aaaaaaaaaaaa"}}
	raw0, h0 := old.cacheRaw()
	old.CacheHash = h0
	var st State
	if err := json.Unmarshal(mustJSON(State{Entities: map[string]*Entity{k: old}}), &st); err != nil {
		t.Fatal(err)
	}
	read := map[string]map[string]json.RawMessage{k: {"cache": storeReencode(raw0)}}
	hydrate(Pass{Children: kids, Owned: read}, st.Entities, func(string, ...any) {})
	e := st.Entities[k]
	if e.PB == nil || e.PB.Body != "aaaaaaaaaaaa" {
		t.Fatalf("fixture: not read back: %+v", e.PB)
	}
	e.PB = &PBState{Base: json.RawMessage(`{"risk":"low"}`), Body: "bbbbbbbbbbbb", Edits: []time.Time{t0}} // our body write landed on GitHub
	forms := []plugin.FormWrite{{Key: k, Set: map[string]json.RawMessage{"gh": json.RawMessage(`{}`)}, Expect: map[string]json.RawMessage{"gh": json.RawMessage(`{}`)}}}
	cacheWrites(Pass{Children: kids}, st.Entities, nil, forms, func(string, ...any) {})
	if forms[0].Set["cache"] == nil {
		t.Fatalf("fixture: the cache did not go with the gh write: %+v", forms)
	}
	var next State
	if err := json.Unmarshal(mustJSON(st), &next); err != nil {
		t.Fatal(err)
	}
	hydrate(Pass{Children: kids, Owned: read}, next.Entities, func(string, ...any) {}) // the form still holds raw0
	if got := next.Entities[k].PB; got == nil || got.Body != "bbbbbbbbbbbb" || len(got.Edits) != 1 {
		t.Fatalf("after the kept-back write: body bookkeeping %+v, want the one our write left (body bbbbbbbbbbbb, 1 edit)", got)
	}
}

// Review B4, the agreement arm: GitHub's change pulled in a round whose form write is kept back, then a round the
// core cannot read the form, then a read. The agreement is never taken as landed for want of a write the cold round
// did not make. RED (Agreed.Kept gone): GitHub's label is pushed back as if the seat had removed it.
func TestAnUnlandedPullAcrossAColdRoundIsNeverPushedBack(t *testing.T) {
	w := newWriteWorld(t, explicitPRs)
	k := "widget-pr-7"
	w.moveKey = "gh"
	pr7 := w.gh.prs["acme/widget"][7]
	pr7.Labels.Nodes = append(pr7.Labels.Nodes, struct {
		Name string `json:"name"`
	}{"blocked"})
	pr7.Labels.TotalCount++
	bump(pr7)
	w.moveAt = k
	w.round()
	if w.gh.landed != 0 || slices.Contains(w.formGH(k).Labels, "blocked") {
		t.Fatalf("fixture: the write landed (landed %d, labels %v)", w.gh.landed, w.formGH(k).Labels)
	}
	w.unread = map[string]bool{k: true}
	w.round()
	w.round()
	if m := w.mutations(); len(m) != 0 {
		t.Fatalf("GitHub's label was pushed back: %q", m)
	}
	if got := w.formGH(k).Labels; !slices.Equal(got, []string{"area:core", "blocked"}) {
		t.Fatalf("form labels %v, want GitHub's pulled in", got)
	}
}
