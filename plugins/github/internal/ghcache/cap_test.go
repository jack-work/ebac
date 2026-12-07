package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/poll"
	praxisstd "github.com/jack-work/ebac/internal/praxis"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// #71w: creates stalled at the form cap (11-26 03Z, 11-27 21-22Z, 11-28 02Z):
// the cap filled with our own created issues and live PRs; a waiting create
// never evicted an ended form, never outranked a new PR, paid a listing every
// round and raised nothing.

const capRepo = "acme/widget"

type capCase struct {
	live, ended, fresh []int // PRs: held and open, held and merged (in their grace), open and not yet tracked
	labeled            []int // of the live PRs, those a label rule holds too (#71y)
	explicit           []int // issues an explicit rule asks for by number, not yet held (#71z)
	explicitPRs        []int // PRs an explicit rule asks for by number (#71gg D2: one of ours is still tier 1)
	ours               []int // our created issues, held and open
	creates            int   // creates recorded "creating" (they post this round)
	max                int
	ttl                time.Duration
	endedAt            time.Time // when the ended PRs were first seen merged
}

type capWorld struct {
	gh     comboGH
	cg     *createGH
	st     State
	kids   map[string]string
	asks   map[string]json.RawMessage
	cfg    *Config
	ttl    time.Duration
	order  []string                              // the ended keys, longest-ended first
	reg    map[string]any                        // the register's sync key as last written (a round writes it only when it changes)
	regW   int                                   // rounds that wrote the register
	owned  map[string]map[string]json.RawMessage // the entity forms' keys as the core reads them (nil: none passed)
	ours   string                                // Pass.Ours ("" is "ours": the PRs' author is not ours)
	landed int                                   // how many of the last reply's writes landed
	// archived are the forms the core keeps archived (runtime.archived_children, #71gg D1)
	archived map[string]model.ArchivedChild
	caches   map[string]json.RawMessage // the forms' cache keys as landed (#71gg D1)
	// dropRetire: the retire of these keys does not land (a write before it was kept back): the core stops there.
	dropRetire map[string]bool
	// unread: the forms the core could not read this round (internal/poll readOwned skips them)
	unread map[string]bool
	// schemas: the PR body schemas the core passes (nil: none)
	schemas map[string]json.RawMessage
}

func newCapWorld(t *testing.T, cc capCase, now time.Time) *capWorld {
	t.Helper()
	prs := map[int]*PR{}
	open := []int{}
	for _, n := range append(append([]int{}, cc.live...), cc.fresh...) {
		prs[n] = synthPR(t, n, "our-author", nil, false, 0)
		open = append(open, n)
	}
	for _, n := range cc.ended {
		pr := synthPR(t, n, "our-author", nil, false, 0)
		pr.State = "MERGED"
		prs[n] = pr
	}
	fg := &fakeGH{t: t, failLand: -1, children: map[string]string{}, prs: map[string]map[int]*PR{capRepo: prs},
		search: map[string][]int{"repo:" + capRepo + " is:pr is:open author:our-author": open}}
	rules := fmt.Sprintf(`{"repo":%q,"author":["our-author"]}`, capRepo)
	if len(cc.explicit) > 0 {
		ns := make([]string, len(cc.explicit))
		for i, n := range cc.explicit {
			ns[i] = fmt.Sprint(n)
		}
		rules += fmt.Sprintf(`,{"repo":%q,"issues":[%s]}`, capRepo, strings.Join(ns, ","))
	}
	if len(cc.explicitPRs) > 0 {
		ns := make([]string, len(cc.explicitPRs))
		for i, n := range cc.explicitPRs {
			ns[i] = fmt.Sprint(n)
		}
		rules += fmt.Sprintf(`,{"repo":%q,"prs":[%s]}`, capRepo, strings.Join(ns, ","))
	}
	if len(cc.labeled) > 0 {
		fg.search["repo:"+capRepo+` is:pr is:open label:"keep"`] = cc.labeled
		rules += fmt.Sprintf(`,{"repo":%q,"label":["keep"]}`, capRepo)
	}
	cg := &createGH{now: now}
	w := &capWorld{gh: comboGH{fakeGH: fg, c: cg}, cg: cg, kids: map[string]string{}, asks: map[string]json.RawMessage{}, ttl: cc.ttl}
	raw := fmt.Sprintf(`{"repos":[%q],"max":%d,"rules":[%s],"ttl":{"closed":%q}}`,
		capRepo, cc.max, rules, cc.ttl.String())
	w.cfg, w.ttl = cfg(t, raw)
	w.st = State{Entities: map[string]*Entity{}, Creates: map[string]*Create{}, OurIssues: map[string]Ref{}}
	recent := now.Add(-time.Minute) // marks just read: nothing is due but what this round searches
	slot := 0
	hold := func(k string, e *Entity) {
		slot++
		w.kids[k] = fmt.Sprintf("@%08d", slot)
		e.Digest, e.MarkAt, e.Since, e.Seen, e.Tier = "d", recent, now.Add(-48*time.Hour), recent, "hot"
		w.st.Entities[k] = e
	}
	for _, n := range cc.live {
		hold(ChildKey(capRepo, n), &Entity{Repo: capRepo, N: n, State: "OPEN"})
	}
	for i, n := range cc.ended {
		k := ChildKey(capRepo, n)
		// The first ended PR ended earliest: it is the one a create evicts first.
		hold(k, &Entity{Repo: capRepo, N: n, State: "MERGED", EndedAt: cc.endedAt.Add(time.Duration(i) * time.Minute)})
		w.order = append(w.order, k)
	}
	for _, n := range cc.ours {
		k := IssueKey(capRepo, n)
		hold(k, &Entity{Kind: KindIssue, Repo: capRepo, N: n, State: "OPEN"})
		w.st.OurIssues[k] = Ref{Repo: capRepo, N: n, Issue: true}
	}
	for i := 1; i <= cc.creates; i++ {
		id := fmt.Sprintf("%012d", i)
		raw := askIn(capRepo, id, nil)
		w.asks[id] = raw
		w.st.Creates[id] = &Create{Repo: capRepo, State: "creating", At: now.Add(-time.Hour), Req: hashJSON(raw), Title: "t",
			Body: "b\n" + praxisstd.Marker(id), Praxis: raw}
	}
	return w
}

// run is one round as the core runs it: wake set is a write-only round.
func (w *capWorld) run(t *testing.T, now time.Time, wake bool) Result {
	t.Helper()
	ours := "ours"
	if w.ours != "" {
		ours = w.ours
	}
	// The core reads every child form it holds (internal/poll readOwned): its seat keys and its cache (#71gg D2: a
	// form not read is never one the cap may move).
	owned := map[string]map[string]json.RawMessage{}
	for k := range w.kids {
		if w.unread[k] {
			continue
		}
		m := map[string]json.RawMessage{}
		for kk, v := range w.owned[k] {
			m[kk] = v
		}
		if c, ok := w.caches[k]; ok {
			m["cache"] = c
		}
		owned[k] = m
	}
	p := Pass{Reviewers: testRV, Config: w.cfg, ClosedTTL: w.ttl, Now: now, Auth: authFor(capRepo), Ours: ours, Children: copyKids(w.kids), PraxisNew: w.asks,
		Owned: owned, Landed: w.landed, Archived: maps.Clone(w.archived), Schemas: w.schemas} // the core lands the writes (below)
	if wake {
		p.Wake = map[string]bool{"@register": true}
	}
	r, err := Run(context.Background(), w.gh, w.st, p)
	if err != nil {
		t.Fatal(err)
	}
	crit := ghcCritic(copyKids(w.kids))
	crit.Runtime.ArchivedChildren = maps.Clone(w.archived)
	if err := poll.ValidateForms(crit, &plugin.Reply{Forms: r.Forms}); err != nil {
		t.Fatalf("the core refuses the round's reply: %v", err)
	}
	landed := 0
	for _, f := range r.Forms { // the core lands every write (until one it cannot)
		if f.Retire && w.dropRetire[f.Key] {
			break
		}
		landed++
		switch _, ok := w.kids[f.Key]; {
		case f.Unarchive:
			w.kids[f.Key] = w.archived[f.Key].ID
			delete(w.archived, f.Key)
		case f.Retire && f.Keep:
			if w.archived == nil {
				w.archived = map[string]model.ArchivedChild{}
			}
			w.archived[f.Key] = model.ArchivedChild{ID: w.kids[f.Key], Until: now.Add(model.ChildLease)}
			delete(w.kids, f.Key)
		case f.Retire:
			delete(w.kids, f.Key)
		case !ok:
			w.kids[f.Key] = "@new-" + f.Key
		}
		if !f.Retire && !f.Unarchive && w.owned != nil && len(f.Set) > 0 { // the form keeps what was written
			if w.owned[f.Key] == nil {
				w.owned[f.Key] = map[string]json.RawMessage{}
			}
			for k, v := range f.Set {
				w.owned[f.Key][k] = v
			}
		}
	}
	w.landed = landed
	// The forms keep the caches written (as the core reads them back); the round after reads them, so a first cache
	// is confirmed (#71gg D1).
	for _, f := range r.Forms[:landed] {
		if c, ok := f.Set["cache"]; ok {
			if w.caches == nil {
				w.caches = map[string]json.RawMessage{}
			}
			w.caches[f.Key] = storeReencode(c)
		}
	}
	read := map[string]map[string]json.RawMessage{}
	for k := range w.kids {
		read[k] = map[string]json.RawMessage{"cache": w.caches[k]}
	}
	if h := hydrate(Pass{Reviewers: testRV, Children: w.kids, Owned: read}, r.State.Entities, func(string, ...any) {}); len(h.lost) > 0 {
		t.Fatalf("a cache written does not read back: %v", h.lost)
	}
	tracked := 0
	for k := range w.kids {
		if k != RootsKey(capRepo) { // issue-trees: a repo's roots form rides outside config.max, within MaxMax
			tracked++
		}
	}
	if tracked > maxForms(w.cfg) || len(w.kids) > MaxMax {
		t.Fatalf("the child set is %d forms (%d tracked), past max %d", len(w.kids), tracked, maxForms(w.cfg))
	}
	w.st = r.State
	if r.Register != nil {
		w.reg, w.regW = r.Register, w.regW+1
	}
	return r
}

func retires(r Result) []string {
	var out []string
	for _, f := range r.Forms {
		if f.Retire {
			out = append(out, f.Key)
		}
	}
	return out
}

func waitingAlarm(reg map[string]any, id string) any {
	al, _ := reg["alarm"].(map[string]any)
	cw, _ := al["create-waiting"].(map[string]any)
	return cw[id]
}

func seq(from, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = from + i
	}
	return out
}

// A cap full of ENDED forms: the create takes the longest-ended form's slot in
// that round, a write-only round too (eviction needs no read).
func TestCapAWaitingCreateEvictsTheLongestEndedForm(t *testing.T) {
	for _, wake := range []bool{false, true} {
		t.Run(fmt.Sprintf("write-only=%v", wake), func(t *testing.T) {
			now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
			w := newCapWorld(t, capCase{live: seq(1, 55), ended: seq(100, 5), ours: seq(500, 30), creates: 1, max: 90,
				ttl: 6 * time.Hour, endedAt: now.Add(-time.Hour)}, now)
			r := w.run(t, now, wake)
			if len(w.cg.mutations) != 1 {
				t.Fatalf("creates posted %d (want 1): log %v", len(w.cg.mutations), r.Log)
			}
			if got := retires(r); len(got) != 1 || got[0] != w.order[0] {
				t.Fatalf("retires %v (want only the longest-ended %s)", got, w.order[0])
			}
		})
	}
}

// A cap full of LIVE forms: the create waits, pays no listing while no slot
// can be had, and raises one create-waiting alarm from its second round on
// (the same value every round: the register is not rewritten for it).
func TestCapAFullCapOfLiveFormsAlarmsOnceAndSpendsNothing(t *testing.T) {
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 60), ours: seq(500, 30), creates: 1, max: 90, ttl: 6 * time.Hour}, now)
	var alarms []string
	var wrote []int
	for i := range 3 {
		r := w.run(t, now.Add(time.Duration(i)*10*time.Second), true)
		alarms = append(alarms, fmt.Sprint(waitingAlarm(w.reg, "000000000001")))
		wrote = append(wrote, w.regW)
		if len(retires(r)) != 0 {
			t.Fatalf("round %d retired %v: no live form yields to a create", i+1, retires(r))
		}
	}
	if len(w.cg.mutations) != 0 || w.cg.reads != 0 {
		t.Fatalf("with no slot the create posted %d and listed %d time(s) (want 0 and 0)", len(w.cg.mutations), w.cg.reads)
	}
	if alarms[0] != "<nil>" || alarms[1] == "<nil>" || alarms[2] != alarms[1] || wrote[2] != wrote[1] {
		t.Fatalf("create-waiting alarm by round: %q, register writes %v (want none, then one value, not written again)", alarms, wrote)
	}
	if !strings.Contains(alarms[1], "90") {
		t.Fatalf("the alarm does not name the cap: %s", alarms[1])
	}
}

// A create outranks a NEW PR: with one free slot, the create takes it and the
// new PRs are not admitted (logged), the cap and the round's reply hold.
func TestCapACreateOutranksANewPR(t *testing.T) {
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 59), fresh: seq(200, 2), ours: seq(500, 30), creates: 1, max: 90, ttl: 6 * time.Hour}, now)
	w.unread = map[string]bool{}
	for _, n := range seq(500, 30) { // not idle-archivable: the row is about the create and the new PRs
		w.unread[IssueKey(capRepo, n)] = true
	}
	r := w.run(t, now, false)
	if len(w.cg.mutations) != 1 {
		t.Fatalf("creates posted %d (want 1): log %v", len(w.cg.mutations), r.Log)
	}
	for _, n := range []int{200, 201} {
		if _, ok := w.kids[ChildKey(capRepo, n)]; ok {
			t.Fatalf("new PR %d took a slot from the create", n)
		}
	}
	if !strings.Contains(strings.Join(r.Log, "\n"), "not tracked") {
		t.Fatalf("the PRs left out are not logged: %v", r.Log)
	}
}

// #71gg D2: no reserve for our issues: PRs take every free slot (70 PRs + 5
// issues of ours under max 90 are all tracked; under the old reserve of 30
// only 60 PRs were).
func TestCapPRsTakeEveryFreeSlot(t *testing.T) {
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 50), fresh: seq(200, 20), ours: seq(500, 5), max: 90, ttl: 6 * time.Hour}, now)
	w.run(t, now, false)
	prs := 0
	for k := range w.kids {
		if strings.Contains(k, "-pr-") {
			prs++
		}
	}
	if prs != 70 {
		t.Fatalf("%d PR forms after admission (want all 70: no reserve)", prs)
	}
}

// ttl.closed is honoured across write-only rounds: a merged PR and a closed
// issue of ours retire at the first full round past it, never before.
func TestCapEndedFormsRetireAtTTLAcrossWriteOnlyRounds(t *testing.T) {
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 3), ended: []int{100}, ours: []int{500}, max: 90, ttl: time.Hour, endedAt: now}, now)
	w.st.Entities[IssueKey(capRepo, 500)].State, w.st.Entities[IssueKey(capRepo, 500)].EndedAt = "CLOSED", now
	at := now
	for i := range 5 { // write-only rounds through the hour
		at = now.Add(time.Duration(i+1) * 13 * time.Minute)
		w.run(t, at, true)
	}
	if _, ok := w.kids[ChildKey(capRepo, 100)]; !ok {
		t.Fatal("a write-only round retired an ended form before its ttl was judged by a full round")
	}
	r := w.run(t, now.Add(time.Hour+time.Minute), false)
	got := strings.Join(retires(r), ",")
	if !strings.Contains(got, ChildKey(capRepo, 100)) || !strings.Contains(got, IssueKey(capRepo, 500)) {
		t.Fatalf("past ttl.closed the full round retired %q (want the merged PR and the closed issue of ours)", got)
	}
	if _, ok := w.st.OurIssues[IssueKey(capRepo, 500)]; ok {
		t.Fatal("a retired issue of ours is still ours (it would be enrolled again)")
	}
}

// #71gg D2: reserve_ours is gone; a config still naming it is refused (not
// silently ignored).
func TestCapReserveOursIsRefused(t *testing.T) {
	raw := `{"repos":["a/b"],"max":40,"reserve_ours":10,"rules":[{"author":["x"]}]}`
	if _, _, err := ParseConfig(json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "reserve_ours") {
		t.Fatalf("ParseConfig(%s) = %v, want an error naming reserve_ours", raw, err)
	}
}
