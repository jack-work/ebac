package ghcache

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/plugin"
)

func (rd *roundRun) diff() {
	rd.match()
	rd.lifetimes()
	rd.admit()
	rd.readForms()
	rd.planDeep()
}

func (rd *roundRun) match() {
	ents, now, p, matched, explicit := rd.ents, rd.now, rd.p, rd.matched, rd.explicit
	for k, rule := range explicit {
		if rd.wakeOnly {
			break // nothing was read: no rule matched anything new
		}
		if r0, ok := matched[k]; !ok || rule < r0 {
			matched[k] = rule
		}
	}
	for k, rule := range matched {
		e := ents[k]
		e.Seen, e.Rule, e.Tier = now, rule, tierOr(p.Config.Rules[rule].Tier)
	}
	for k := range rd.r.State.OurIssues {
		if _, ok := matched[k]; !ok && ents[k] != nil {
			// ours: tracked without a rule, at OursIssueTier (#71gg D4b: one
			// held from before, hot, is re-tiered here in its first round). A
			// write-only round matched no rule: a rule-named one keeps its tier.
			ents[k].Seen = now
			if _, named := explicit[k]; !named {
				ents[k].Tier = OursIssueTier
			}
		}
	}
	if rd.doSearch && rd.complete {
		// #71gg: which PRs are ours, as of this complete search.
		for k, e := range ents {
			if e.Kind == KindIssue {
				continue
			}
			e.Mine = rd.mine[k]
		}
	}
	rd.returning = idleBack(&rd.r.State, ents, rd.marks, rd.by, rd.mine, explicit, rd.doSearch && rd.complete, now, rd.logf)
	idleIssuesBack(&rd.r.State, ents, rd.marks, rd.missing, now, rd.logf)
}

// lifetimes: a PR that does not resolve (deleted, an issue number) is dropped
// (one GitHub has answered before only after NotFoundAfter reads in a row: a
// transient NOT_FOUND must not retire a form, #124); an ended or no longer
// matching one keeps its form for ClosedTTL, then retires (renamed; its lease
// lapses).
func (rd *roundRun) lifetimes() {
	ents, p, now := rd.ents, rd.p, rd.now
	for k := range rd.missing {
		if notFoundKept(ents[k], k, rd.logf) {
			continue
		}
		what := "a PR"
		if e := ents[k]; e != nil && e.Kind == KindIssue {
			what = "an issue"
		}
		rd.logf("%s: not found (deleted, transferred or not %s): dropped", k, what)
		if e := ents[k]; e != nil && hasForm(p, k, e) {
			rd.retire[k] = true
		}
		delete(ents, k)
	}
	for k, e := range ents {
		if rd.wakeOnly {
			break // lifetimes move on reads, and a write-only round reads nothing
		}
		isExplicit := trackedExplicitly(k, rd.explicit, rd.r.State.OurIssues)
		gone := e.ended() || (rd.doSearch && rd.complete && !rd.inSearch[k] && !isExplicit)
		switch {
		case !gone:
			e.EndedAt = time.Time{}
		case e.EndedAt.IsZero():
			e.EndedAt = now
		case !now.Before(e.EndedAt.Add(p.ClosedTTL)):
			if hasForm(p, k, e) {
				rd.retire[k] = true
			}
			delete(ents, k)
		}
	}
}

// admit is the cap (#71gg D2): one ranked admission (admit.go).
func (rd *roundRun) admit() {
	ents, p := rd.ents, rd.p
	rd.idled = map[string]*Entity{}
	rd.capr = admitAtCap(p, &rd.r.State, ents, rd.marks, rd.explicit, rd.mine, rd.returning, rd.retire, rd.idled, rd.wakeOnly, rd.now, rd.logf)
	for k := range rd.returning {
		if ents[k] != nil {
			delete(rd.r.State.Idle, k) // back: tracked again (one not admitted stays idle, back next round)
		}
	}
	// One alarm while our issues crowd the PRs out (wick-cymbal, #71y): PR
	// tracking under MinTrackedPRs with the slots held by our issues (with
	// work open: an idle one yields its slot to any PR, #71gg D2).
	capr := rd.capr
	rd.crowded = p.Ours != "" && capr.prsHeld < MinTrackedPRs && capr.ourHeld+capr.waiting > capr.limit-MinTrackedPRs
	// #71gg D1: an issue of ours back from idle that the cap admitted is
	// unarchived (tracked again once its form is live); an idle one alarms
	// before its archived form lapses.
	rd.r.Forms = append(rd.r.Forms, unarchiveBacks(p, &rd.r.State, ents, rd.idled, func(k, d string) { rd.idleAlarms = append(rd.idleAlarms, [2]string{k, d}) }, rd.now, rd.logf)...)
}

// readForms: the entity forms as the core read them: acked alarms clear; a
// form asking for a write, edited outside its write fields or unparseable is
// read deep this round (the three-way runs on a fresh GitHub read).
func (rd *roundRun) readForms() {
	p := rd.p
	sy := &syncer{ctx: rd.ctx, gh: rd.gh, p: p, now: rd.now, logf: rd.logf, children: p.Children, inflight: inFlight(&rd.r.State), pbEdits: map[string]int{}}
	rd.sy = sy
	sy.driftCheck(&rd.r.State, rd.wakeOnly)
	sy.drift = rd.r.State.Drift
	for _, k := range slices.Sorted(maps.Keys(rd.hyd.lost)) {
		if e := rd.ents[k]; e != nil {
			sy.alarm(k, e, AlarmCacheLost, "cache", rd.hyd.lost[k]+": its bookkeeping is rebuilt from GitHub and its form, so a form edit not yet written to GitHub may be overwritten", nil, nil, nil)
		}
	}
	rd.forms = map[string]*formView{}
	rd.forced = map[string]bool{}
	rd.asked = map[string]futileProbe{}
	rd.renderDue = map[string]bool{}
	for k, e := range rd.ents {
		owned, ok := p.Owned[k]
		if !ok || !rd.inScope(k) {
			continue
		}
		rd.judgeForm(k, e, readForm(owned))
	}
}

func (rd *roundRun) judgeForm(k string, e *Entity, fv *formView) {
	p, sy := rd.p, rd.sy
	rd.forms[k] = fv
	for _, key := range fv.acks {
		if _, had := e.Alarms[key]; had {
			delete(e.Alarms, key)
			switch key {
			case AlarmConflict + "." + FieldBodyAlarm:
				// acked: the body as GitHub has it now is the one re-rendered over
				e.PraxisBody, e.PraxisSeen = "", PraxisAcked
			case AlarmConflict + "." + FieldTitleAlarm:
				// acked: the title as GitHub has it now is the one re-rendered over
				e.PraxisTitle, e.PraxisSeen = "", PraxisAcked
			default:
				pbAcked(e, key)
			}
			_, field, _ := strings.Cut(key, ".")
			delete(e.Conflicts, field)
			delete(e.Tries, field)
			rd.redoBecause(k, e, "ack")
			rd.forced[k] = true
			rd.logf("%s: sync.alarm.%s acked: cleared", k, key)
		}
	}
	if e.Kind == KindIssue && hasPraxis(fv.praxisRaw) {
		// #71aa: a praxis change (adopt, edit) re-renders the body: read it
		// deep now, so the write runs on a fresh GitHub read.
		switch _, created := rd.r.State.OurIssues[k]; {
		case created && e.PraxisSeen == "":
			// Created by the cache: its body was rendered from these keys
			// at create. Seeded here, not rewritten (no deploy catch-up).
			e.PraxisSeen, e.Render = hash12(string(fv.praxisRaw)), RenderEpoch
		case hash12(string(fv.praxisRaw)) != e.PraxisSeen:
			rd.redoBecause(k, e, "praxis")
		}
		// An ended issue keeps no base, so it is never judged: not due.
		rd.renderDue[k] = e.Render < RenderEpoch && e.EndedAt.IsZero()
	}
	reason := ""
	switch {
	case fv.bad != nil:
		reason = "unparseable"
	case fv.gh != nil && e.Base == nil && e.EndedAt.IsZero():
		// No base yet (a form written before the write path, or an
		// entity back from its end): read it deep now, so a base is
		// agreed within one round. An ended one has none (shed).
		reason = "no-base"
	case pendingWrite(p, fv, e):
		reason = "pending-write"
	case formEdited(fv, e):
		reason = "form-edit"
	}
	switch {
	case reason == "":
		clearFutile(e) // nothing asked: the bound is spent
	case futileAsk(e, fv, reason):
		// #162: its last deep read for this same ask changed nothing.
		sy.alarm(k, e, AlarmFutile, reason, "the form asks for a write ("+reason+") that its last deep read did not change: not read deep again until the form or the PR changes", nil, nil, nil)
		rd.logf("%s: %s asked again, unchanged since a deep read that changed nothing: not read deep", k, reason)
		rd.asked[k] = futileProbe{ask: e.Futile, before: writeState(e)} // read deep for another reason: judged too
	default:
		rd.redoBecause(k, e, reason)
		if futileGated[reason] {
			rd.asked[k] = futileProbe{ask: formAskHash(fv), before: writeState(e)}
		}
	}
}

type deepPlan struct {
	epochDue   []string               // read deep last at a lower DeepEpoch or judged by an older renderer, nothing else due (#71ee, #71dd2)
	checksLeft int                    // CHECK-only moves left unread this round (CI still running)
	markWrites map[string]pendingMark // this round's writes from the marks alone (#71gg D4b), by form
}

// planDeep: deep reads for new entities, moved FORM fields of the mark, moved
// heads and redos (a pending write among them). A CHECK-only move (digest,
// rollup, or merge_state turning BLOCKED/UNSTABLE from another computed value)
// is read once CI settles, or hourly while it never does (#71gg D4, D4b).
// mergeable / merge_state otherwise follow the mark (d4.go).
func (rd *roundRun) planDeep() {
	ents, r := rd.ents, &rd.r
	dp := &deepPlan{markWrites: map[string]pendingMark{}}
	for k, e := range ents {
		rd.planEntity(dp, k, e)
	}
	if dp.checksLeft > 0 {
		rd.logf("checks-only mark moves left unread while CI runs: %d (#71gg D4)", dp.checksLeft)
		r.Telemetry.ChecksLeft = dp.checksLeft
	}
	sort.Strings(dp.epochDue)
	for _, k := range dp.epochDue[:min(len(dp.epochDue), EpochPerRound)] {
		why := "epoch"
		if ents[k].Epoch >= DeepEpoch {
			why = "render" // only its praxis render is older (#71dd2)
		}
		rd.deep = append(rd.deep, refOf(ents[k]))
		r.Telemetry.Deep = append(r.Telemetry.Deep, DeepRec{PR: ents[k].N, Repo: ents[k].Repo, Why: why})
		delete(dp.markWrites, k) // its deep read writes the form (one write per form)
	}
	for _, k := range slices.Sorted(maps.Keys(dp.markWrites)) {
		mw := dp.markWrites[k]
		if mw.apply != nil {
			mw.apply()
		}
		r.Forms = append(r.Forms, mw.fw)
	}
	if len(r.Telemetry.Deep) > 0 {
		rd.logf("deep reasons: %s (#71gg D4b)", deepReasons(r.Telemetry.Deep))
	}
	deep := rd.deep
	sort.Slice(deep, func(i, j int) bool {
		if deep[i].Repo != deep[j].Repo {
			return deep[i].Repo < deep[j].Repo
		}
		return deep[i].N < deep[j].N
	})
}

func (rd *roundRun) planEntity(dp *deepPlan, k string, e *Entity) {
	p, now, sy, moved, why := rd.p, rd.now, rd.sy, rd.headMoved, rd.why
	if e.cold {
		return // its cache is unknown this round (#71gg D1)
	}
	if rd.wakeOnly && !(p.Wake[k] && seatAsked[why[k]]) {
		return // a write-only round reads only what a seat asked to write
	}
	m, ok := rd.marks[k]
	if ok && e.Kind != KindIssue && knownMerge(m.Mergeable) && knownMerge(m.MergeState) {
		e.Unsettled = false // GitHub has computed both: no longer stuck UNKNOWN (#71gg D4b)
	}
	stuck := e.Unsettled && !now.Before(e.DeepAt.Add(UnknownEvery))
	// CHECK-only: no FORM field moved, and the checks moved (now, or unread
	// since the deep read), or CI is unsettled (the hourly guard runs on
	// the clock, moved or not).
	settled := !ok || checksSettled(m.Checks)
	trig := ok && checkTrigger(e.Mark, m)
	checksOnly, checksWhy := ok && !e.DeepAt.IsZero() && !formMoved(e.Mark, m) && (trig || e.ChecksMoved || !settled), ""
	if checksOnly {
		switch {
		case settled:
			checksWhy = "checks-settled"
		case !now.Before(e.DeepAt.Add(ChecksStuckEvery)):
			checksWhy = "checks-unsettled"
		}
	}
	markDue := ok && (readMoved(e.Mark, m) || checksOnly) && (!checksOnly || checksWhy != "")
	if moved[k] || e.Redo || (ok && (e.DeepAt.IsZero() || markDue || stuck)) {
		rd.deep = append(rd.deep, refOf(e))
		rec := deepWhy(k, e, moved[k], why[k], ok, m, stuck)
		if checksOnly && !moved[k] && !e.Redo {
			switch rec.Why, rec.Moved = checksWhy, markMoved(e.Mark, m); checksWhy {
			case "":
				rec.Why = "unknown-backoff" // only the UNKNOWN backoff reads a CHECK-only move mid-run
			case "checks-unsettled":
				rd.logf("%s#%d: checks unsettled at %s (%s): read deep, hourly guard (last deep read %s, #71gg D4)",
					e.Repo, e.N, now.Format(time.RFC3339), m.Checks, e.DeepAt.Format(time.RFC3339))
			}
		}
		rd.r.Telemetry.Deep = append(rd.r.Telemetry.Deep, rec)
		return
	}
	// mergeable / merge_state: followed from the mark, never a deep read (#71gg D4b). The write (folded with a
	// merge-down) waits until this round's deep set is final: a form read deep this round (an epoch read) is
	// written once, by its deep read (review B3).
	var markWrite *plugin.FormWrite
	var markApply func()
	if ok {
		markWrite, markApply = sy.mergeFromMark(p, k, e, m)
	}
	if checksOnly && trig {
		dp.checksLeft++
		if !e.ChecksMoved && checksSettled(e.Mark.Checks) && !settled {
			// settled -> unsettled (a re-run, a late check): the mark alone
			// takes merge_ready down (planner 12-03, #71gg D4 N1).
			if fw, ok := sy.mergeNotReady(k, e, m); ok {
				if markWrite == nil {
					markWrite = &fw
				} else {
					maps.Copy(markWrite.Set, fw.Set)
				}
			}
		}
		e.ChecksMoved = true
	}
	if markWrite != nil {
		dp.markWrites[k] = pendingMark{fw: *markWrite, apply: markApply}
	}
	if !rd.wakeOnly && !e.DeepAt.IsZero() && (e.Epoch < DeepEpoch || rd.renderDue[k]) {
		dp.epochDue = append(dp.epochDue, k)
	}
}
