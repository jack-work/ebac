package ghcache

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"
)

// Run is one round.
func Run(ctx context.Context, gh GitHub, prev State, p Pass) (Result, error) {
	if m := p.Reviewers.Missing(); len(m) > 0 {
		return Result{State: prev}, fmt.Errorf("the trusted config does not set %s (#147b)", strings.Join(m, ", "))
	}
	rd := newRoundRun(ctx, gh, prev, p)
	rd.hydrate()
	if err := rd.fetch(); err != nil {
		return rd.r, err
	}
	rd.diff()
	rd.write()
	return rd.r, nil
}

type roundRun struct {
	ctx      context.Context
	gh       GitHub
	prev     State
	p        Pass
	r        Result
	ents     map[string]*Entity
	now      time.Time
	wakeOnly bool
	retire   map[string]bool
	hyd      hydration
	// why is each entity's reason to be read deep this round (telemetry):
	// the first reason set wins.
	why   map[string]string
	roots map[string]string

	headMoved  map[string]bool
	searches   []Search
	doSearch   bool
	inSearch   map[string]bool
	matched    map[string]int             // the first rule that matched each PR this round
	by         map[string]map[string]bool // the selectors (ByAuthor, ...) that found each PR this round
	mine       map[string]bool            // PRs an author search for p.Ours found this round (#71gg)
	explicit   map[string]int
	due        []Ref
	marks      map[string]Mark
	missing    map[string]bool
	unresolved map[string]int // listed numbers GitHub resolves to nothing, by key: their rule (#124)
	complete   bool           // every search answered whole (no PR past SearchFirst)

	returning  map[string]bool
	idled      map[string]*Entity // the issues of ours archived idle this round: their cache goes to their form (#71gg D1)
	capr       capResult
	crowded    bool
	idleAlarms [][2]string
	sy         *syncer
	forms      map[string]*formView
	forced     map[string]bool
	asked      map[string]futileProbe // seat-asked deep reads this round, judged at its end (#162)
	renderDue  map[string]bool        // issues with praxis judged by an older renderer (#71dd2)
	deep       []Ref
}

func newRoundRun(ctx context.Context, gh GitHub, prev State, p Pass) *roundRun {
	rd := &roundRun{ctx: ctx, gh: gh, prev: prev, p: p, r: Result{State: carried(prev)},
		now: p.Now.UTC(), wakeOnly: len(p.Wake) > 0, retire: map[string]bool{}, why: map[string]string{}}
	rd.ents = rd.r.State.Entities
	return rd
}

func carried(prev State) State {
	st := State{Entities: map[string]*Entity{}, SearchAt: prev.SearchAt, Creates: map[string]*Create{}, OurIssues: map[string]Ref{},
		RegHash: prev.RegHash, DeepBatch: prev.DeepBatch}
	for k, e := range prev.Entities {
		c := *e
		st.Entities[k] = &c
	}
	// Creations carry over every round (create.go): their record-first rule
	// rests on this state, and so does the tracking of the issues they made.
	for id, c := range prev.Creates {
		cc := *c
		st.Creates[id] = &cc
	}
	maps.Copy(st.OurIssues, prev.OurIssues)
	if len(prev.Drift) > 0 {
		st.Drift = map[string]*Drift{}
		for repo, d := range prev.Drift {
			dd := *d
			st.Drift[repo] = &dd
		}
	}
	if len(prev.Imports) > 0 {
		st.Imports = map[string]*Import{}
		for id, im := range prev.Imports {
			c := *im
			c.Missing = maps.Clone(im.Missing)
			st.Imports[id] = &c
		}
	}
	if len(prev.PRNews) > 0 {
		st.PRNews = map[string]*PRCreate{}
		for id, c := range prev.PRNews {
			cc := *c
			st.PRNews[id] = &cc
		}
	}
	if len(prev.Idle) > 0 { // #71y: the PRs retired for a create stay out until they move
		st.Idle = maps.Clone(prev.Idle)
	}
	if len(prev.IdleIssues) > 0 { // #71gg: the issues retired for a PR of ours stay out until they move
		st.IdleIssues = map[string]*IdleIssue{}
		for k, ii := range prev.IdleIssues {
			c := *ii
			st.IdleIssues[k] = &c
		}
	}
	return st
}

func (rd *roundRun) logf(f string, a ...any) { rd.r.Log = append(rd.r.Log, fmt.Sprintf(f, a...)) }

func (rd *roundRun) inScope(k string) bool { return !rd.wakeOnly || rd.p.Wake[k] }

func (rd *roundRun) redoBecause(k string, e *Entity, reason string) {
	e.Redo = true
	if rd.why[k] == "" || rd.why[k] == "retry" {
		rd.why[k] = reason
	}
}

func (rd *roundRun) hydrate() {
	ents, p := rd.ents, rd.p
	// #71gg D1: an issue back from idle whose form is live again is tracked
	// again (its cache read back below), its record done.
	for k, ii := range rd.r.State.IdleIssues {
		if _, held := p.Children[k]; held && ii.Back && ents[k] == nil && ii.Entity != nil {
			c := *ii.Entity
			c.Redo = true // it moved: read deep now its form is live
			ents[k] = &c
			rd.r.State.OurIssues[k] = ii.Ref
			delete(rd.r.State.IdleIssues, k)
		}
	}
	rd.hyd = hydrate(p, ents, rd.logf)
	rd.land()
	for k, e := range ents {
		if _, ok := p.Children[k]; !ok && (e.Digest != "" || rd.hyd.unminted[k]) && !e.Redo {
			rd.redoBecause(k, e, "unminted")
		}
	}
	rd.roots = rootsKeys(p)
	for k := range p.Children {
		if ents[k] == nil && rd.roots[k] == "" {
			rd.retire[k] = true
		}
	}
}

// land: the last reply's writes past forms_landed did not land; an entity
// written but not among the core's children was never minted. Both are read
// and written again. A child the core holds that the cache no longer tracks
// (a retire that did not land) is retired again.
func (rd *roundRun) land() {
	ents, prev, p := rd.ents, rd.prev, rd.p
	for k, e := range ents {
		if e.Redo {
			rd.why[k] = "retry" // the last round's deep read failed or its write did not land
		}
	}
	unlanded := map[string]bool{}
	if p.Landed < len(prev.Wrote) {
		rd.logf("%d of %d form write(s) of the last round did not land: redone", len(prev.Wrote)-p.Landed, len(prev.Wrote))
		for _, k := range prev.Wrote[p.Landed:] {
			unlanded[k] = true
			if e := ents[k]; e != nil {
				rd.redoBecause(k, e, "unlanded")
				e.Digest = "" // what was sent never landed: the rewrite must not be skipped as unchanged
				e.Ended = nil // what the form shows is unknown: taken again from the form
			}
		}
	}
	// A base agreed last round counts once the form shows it: its write
	// landed (or was not needed). An unlanded one is dropped: the form still
	// shows the old base, and a diff against the new one would read GitHub's
	// pulled change as a seat's edit and push it back.
	for k, e := range ents {
		if e.cold {
			if e.Pend != nil && unlanded[k] {
				e.Pend.Kept = true // its write did not land: so it stays, whatever reply comes between
			}
			continue // its base is unknown this round: its agreement waits with it
		}
		if !e.hydrated {
			e.cachedBase, e.cachedRO, e.cachedPB = e.Base, e.RO, e.PB
		}
		switch {
		case e.Pend != nil && (e.Pend.Landed || !unlanded[k] && !e.Pend.Kept):
			e.landPend() // #71gg D1: kept in the index until its cache is written with it (entitycache.go)
		case e.Pend != nil && e.Pend.Pushed != nil && e.Base != nil:
			// The form write did not land, but our GitHub writes did: GitHub
			// and the base agree on those fields (a form still showing the
			// old value asks to write it back).
			b := e.Pend.Pushed.onto(*e.Base)
			e.Base = &b
		}
		e.Pend = nil
	}
	for _, e := range ents {
		e.startBase, e.startRO = e.Base, e.RO
	}
}
