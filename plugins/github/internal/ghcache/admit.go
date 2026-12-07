package ghcache

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// The cap (#71gg D2): at most Config.Max forms, admitted in ONE ranked order
// over the held forms, the new entities and the creates waiting for a slot.
// The tiers, highest first:
const (
	// TierOursPR: an open non-draft PR of ours (an author search for
	// Pass.Ours found it). Never cut: when they alone exceed the cap, the
	// ones left out are an alarm (AlarmCapOurs), never a silent drop.
	TierOursPR = 1
	// TierExplicit: an entity an explicit rule asks for by number.
	TierExplicit = 2
	// TierDemand: a create waiting for a slot, an issue of ours just created
	// (its form is minted this round), an issue of ours with work open.
	TierDemand = 3
	// TierOursDraft: a draft PR of ours (ruling 12-03: a waiting create
	// outranks our drafts).
	TierOursDraft = 4
	// TierOther: every other tracked PR; one an author rule holds
	// before one a label or title tag holds, then the newest activity.
	TierOther = 5
	// TierIdle: an issue of ours with nothing open, the most recently active
	// first (an issue back from idle because it moved is the most recent).
	TierIdle = 6
	// TierEnded: a form ended or no longer matched, kept for ClosedTTL; the
	// longest ended goes first.
	TierEnded = 7
)

// AlarmCapOurs is sync.alarm.cap-ours.<key> on the register: an open PR of
// ours the cap leaves out, because PRs of ours and the forms that may not
// leave fill it (#71gg D2: the cap is wrong; never silent).
const AlarmCapOurs = "cap-ours"

// AlarmCapOver is sync.alarm.cap-over.forms on the register: the forms that
// may not leave this round (PRs of ours, explicit numbers, forms with work
// open) outnumber the cap; none is cut (#71gg D2: never silent).
const AlarmCapOver = "cap-over"

// claim is one candidate for a slot: an entity (held or new) or a waiting
// create (key "").
type claim struct {
	k    string
	tier int
	sub  int       // within a tier: lower first
	act  time.Time // within a sub: newest first
	n    int
	held bool
	// fixed: kept whatever its rank (a held form with work open, or that
	// cannot leave this round, a held PR of ours; an issue of ours just
	// created).
	fixed bool
}

// capResult is what the cap decided, for the alarms and logs after it.
type capResult struct {
	limit, prsHeld, ourHeld, waiting int
	over                             int      // the forms that may not leave, past the cap (AlarmCapOver)
	explicitWaiting                  []string // explicit-rule entities left out
	oursWaiting                      []string // open PRs of ours left out (AlarmCapOurs)
}

// admitAtCap ranks every claim, keeps the first limit, and lets the rest go:
// a held PR is parked in State.Idle (back when it moves), a held issue of
// ours is archived whole (#71gg D1), a held ended form retires, a new entity
// is not admitted, a back-from-idle issue stays idle, a waiting create waits.
// A held form with anything open on it never leaves. Within a tier the newest
// activity wins: a PR parked here comes back only when it moves (idleBack),
// so a quiet form is not churned.
func admitAtCap(p Pass, st *State, ents map[string]*Entity, marks map[string]Mark, explicit map[string]int, mine, returning map[string]bool,
	retire map[string]bool, idled map[string]*Entity, wakeOnly bool, now time.Time, logf func(string, ...any)) capResult {
	res := capResult{limit: entityMax(p), waiting: waitingCreates(st.Creates)}
	var claims []claim
	for k, e := range ents {
		c := claim{k: k, n: e.N, held: hasForm(p, k, e)}
		_, ours := st.OurIssues[k]
		_, named := explicit[k]
		m, read := marks[k]
		if !read {
			m = e.Mark
		}
		switch {
		case c.held && !e.EndedAt.IsZero():
			c.tier, c.act = TierEnded, e.EndedAt
			c.fixed = endedWriteOpen(p, k, e, now) // a write in flight is never retired (#71gg D2 N6)
		case e.Kind != KindIssue && (e.Mine || mine[k]) && !m.Draft:
			// an open non-draft PR of ours is tier 1, an explicit rule naming it or not (ruling 12-03)
			act, _ := time.Parse(time.RFC3339, m.UpdatedAt)
			c.tier, c.act, c.fixed = TierOursPR, act, c.held
		case named:
			c.tier = TierExplicit
			c.fixed = c.held
		case e.Kind == KindIssue:
			back := st.IdleIssues[k] != nil && st.IdleIssues[k].Back
			c.act = idleSince(e)
			switch {
			case !c.held && back:
				c.tier, c.act = TierIdle, now // moved: the most recent of the idle
			case !c.held:
				c.tier, c.fixed = TierDemand, true // just created: its form is minted
			case !ours || st.IdleIssues[k] != nil || !issueIdle(p, st, k, e, marks):
				c.tier, c.fixed = TierDemand, true
			default:
				c.tier = TierIdle
			}
		default: // a PR
			act, _ := time.Parse(time.RFC3339, m.UpdatedAt)
			c.act = act
			switch {
			case e.Mine || mine[k]: // a draft: tier 1 took the others above
				c.tier = TierOursDraft
			default:
				c.tier = TierOther
				if e.Rule < 0 || e.Rule >= len(p.Config.Rules) || len(p.Config.Rules[e.Rule].Author) == 0 {
					c.sub = 1 // a label or title tag holds it: after the author rules' PRs
				}
			}
			if c.held && !c.fixed && !prIdle(p, k, e) {
				c.fixed = true
			}
		}
		if wakeOnly && c.held && c.tier != TierEnded {
			c.fixed = true // a write-only round read nothing: only an ended form (no read needed) leaves on its rank
		}
		claims = append(claims, c)
	}
	for range res.waiting {
		claims = append(claims, claim{tier: TierDemand})
	}
	sort.Slice(claims, func(i, j int) bool {
		a, b := claims[i], claims[j]
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if a.sub != b.sub {
			return a.sub < b.sub
		}
		if !a.act.Equal(b.act) {
			return a.act.After(b.act)
		}
		if a.held != b.held {
			return a.held // at the same activity a held form keeps its slot (no churn)
		}
		if a.n != b.n {
			return a.n > b.n
		}
		return a.k < b.k
	})
	// At most MaxIdleIssues issues are archived idle: past the budget the most
	// recently active held idle issues stay (fixed), so a cut always frees
	// its slot (the reply holds at most limit forms, unless the fixed ones alone
	// exceed it: AlarmCapOver).
	budget := MaxIdleIssues - len(st.IdleIssues)
	var idleHeld []int
	for i, c := range claims {
		if c.held && !c.fixed && c.tier == TierIdle {
			idleHeld = append(idleHeld, i)
		}
	}
	for _, i := range idleHeld[:max(len(idleHeld)-max(budget, 0), 0)] {
		claims[i].fixed = true
	}
	room := res.limit
	fixed := 0
	for _, c := range claims {
		if c.fixed {
			room--
			fixed++
		}
	}
	if room < 0 {
		res.over = -room
		logf("cap %d forms: %d forms may not leave (%d over): PRs of ours, explicit numbers and forms with work open", res.limit, fixed, res.over)
	}
	var cut []claim
	for _, c := range claims {
		switch {
		case c.fixed:
		case room > 0:
			room--
		default:
			cut = append(cut, c)
		}
	}
	var notTracked []string
	for _, c := range cut {
		k := c.k
		if k == "" {
			continue // a waiting create: it waits (create.go alarms a second round)
		}
		e := ents[k]
		switch {
		case c.tier == TierOursPR:
			res.oursWaiting = append(res.oursWaiting, k)
			delete(ents, k)
		case c.tier == TierExplicit:
			res.explicitWaiting = append(res.explicitWaiting, k)
			delete(ents, k)
		case c.held && c.tier == TierEnded:
			retire[k] = true
			delete(ents, k)
			logf("%s: ended, retired at the cap", k)
		case c.held && e.Kind == KindIssue:
			if st.IdleIssues == nil {
				st.IdleIssues = map[string]*IdleIssue{}
			}
			st.IdleIssues[k] = &IdleIssue{Ref: st.OurIssues[k], UpdatedAt: e.Mark.UpdatedAt, Comments: e.Mark.Comments, At: now, Entity: e}
			idled[k] = e
			retire[k] = true
			delete(ents, k)
			logf("%s: issue of ours idle since %s: archived at the cap (tier %d; back when it moves)", k, idleSince(e).UTC().Format(time.RFC3339), c.tier)
		case c.held:
			m, read := marks[k]
			if !read {
				m = e.Mark
			}
			if st.Idle == nil {
				st.Idle = map[string]IdlePR{}
			}
			st.Idle[k] = IdlePR{UpdatedAt: m.UpdatedAt, Head: m.Head, At: now}
			retire[k] = true
			delete(ents, k)
			logf("%s: idle since %s: parked at the cap (tier %d; back when it moves)", k, idleSince(e).UTC().Format(time.RFC3339), c.tier)
		case e.Kind == KindIssue: // back from idle: an issue of ours that moved, no slot
			st.IdleIssues[k].Back = false
			delete(ents, k)
			delete(st.OurIssues, k)
			logf("%s: idle issue of ours moved, but the cap is full: stays idle", k)
		default:
			notTracked = append(notTracked, k)
			delete(ents, k)
		}
	}
	trimIdle(st.Idle)
	if len(notTracked) > 0 {
		logf("cap %d forms: %d PR(s) not tracked: %s (%d create(s) waiting)", res.limit, len(notTracked), strings.Join(notTracked, ","), res.waiting)
	}
	for _, ks := range [][]string{res.oursWaiting, res.explicitWaiting} {
		slices.Sort(ks)
	}
	if len(res.oursWaiting) > 0 {
		logf("cap %d forms: %d open PR(s) of ours wait: the PRs of ours and the forms with work open fill the cap: %s", res.limit,
			len(res.oursWaiting), strings.Join(res.oursWaiting, ","))
	}
	if len(res.explicitWaiting) > 0 {
		logf("cap %d forms: %d explicit-rule entit(ies) wait for a slot: %s", res.limit, len(res.explicitWaiting), strings.Join(res.explicitWaiting, ","))
	}
	for k, e := range ents {
		if _, ours := st.OurIssues[k]; ours {
			res.ourHeld++
		} else if hasForm(p, k, e) {
			res.prsHeld++
		}
	}
	return res
}

// prIdle: a held PR may leave its slot: it is open, its form was read this
// round, and nothing is open on it (a pending write, a redo, an alarm, an
// over-bound episode or conflict, a comment create, a want, a form edit;
// judgeForm's tests, pendingWrite and formEdited: the cap runs before it, so
// a seat's edit is not yet a redo).
func prIdle(p Pass, k string, e *Entity) bool {
	if e.cold || e.ended() || e.Pend != nil || e.Redo || len(e.Alarms) > 0 || len(e.Over) > 0 || len(e.Conflicts) > 0 || len(e.CommentNew) > 0 {
		return false
	}
	owned, ok := p.Owned[k]
	if !ok {
		return false // not read this round: what is open on it is not known
	}
	fv := readForm(owned)
	return !(fv.bad != nil || openWant(fv.want.raw) || pendingWrite(p, fv, e) || formEdited(fv, e))
}

// endedWriteOpen: a held ENDED form may not leave at the cap while a write
// to GitHub is in flight on it (#71gg D2 N6). In flight:
//   - a redo (land resolves every Pend before the cap: an unlanded write
//     is a redo; a cold entity's kept Pend is one too);
//   - its form not read this round: what it asks is not known (as prIdle);
//   - the round it ends, while its write path is not yet shed (Base or PB
//     still held; shed runs after the deep reads): every write the form asks
//     for (pendingWrite, formEdited, a changed praxis), as for an open form;
//   - a comment asked on its form and not yet settled: unrecorded, changed
//     since its created or refused record (create.go judges it again), or
//     recorded "creating" within CreatedTTL of its record (a create whose ask
//     the seat removed is never posted: it holds nothing).
//
// Bounds: from its second ended round the ended mirror reverts label, draft
// and resolved edits (nothing written), so only a comment ask can hold it; a
// same ask still "creating" past CreatedTTL (24 h from its record) no longer
// holds the slot, and every ended form retires at ClosedTTL (lifetimes) whatever
// it holds. Held here, it is a form with work open: tier-1 PRs of ours wait
// behind it (AlarmCapOurs names them).
func endedWriteOpen(p Pass, k string, e *Entity, now time.Time) bool {
	if e.Redo {
		return true
	}
	owned, ok := p.Owned[k]
	if !ok {
		return true
	}
	fv := readForm(owned)
	if e.Base != nil || e.PB != nil {
		if pendingWrite(p, fv, e) || formEdited(fv, e) || (hasPraxis(fv.praxisRaw) && hash12(string(fv.praxisRaw)) != e.PraxisSeen) {
			return true
		}
	}
	for key, ask := range fv.want.New { // an unparseable want shows no ask: none can be posted
		cn := e.CommentNew[key]
		switch {
		case cn == nil:
			return true // asked, not yet recorded
		case cn.Ask != askHash(ask.Body):
			return true // changed since its record: judged again
		case cn.State == "creating" && now.Sub(cn.At) <= CreatedTTL:
			return true
		}
	}
	return false
}

// pendingWrite: the form asks for a write to GitHub (a gh field, a new
// comment, a PR body slot, a merge key citation): judgeForm reads it deep.
func pendingWrite(p Pass, fv *formView, e *Entity) bool {
	return (fv.gh != nil && e.Base != nil && pending(fv.gh, e.Base)) || len(fv.want.New) > 0 || pbPending(fv, e, p.Schemas) ||
		(len(fv.mergeRaw) > 0 && hash12(string(fv.mergeRaw)) != e.MergeIn)
}

// formEdited: a seat edited the form outside its write fields (a read-only
// field or an unknown key): judgeForm reads it deep.
func formEdited(fv *formView, e *Entity) bool {
	return fv.gh != nil && ((e.RO != "" && roHash(fv.gh) != e.RO) || len(fv.unknown) > 0)
}

// issueIdle: a held issue of ours may be archived: the core holds its form,
// it is open, did not move this round, and nothing is open on it (prIdle's
// list, and a praxis edit not yet rendered).
func issueIdle(p Pass, st *State, k string, e *Entity, marks map[string]Mark) bool {
	if _, held := p.Children[k]; !held {
		return false // only a form the core holds can be archived whole
	}
	if m, read := marks[k]; read && (m.UpdatedAt != e.Mark.UpdatedAt || m.Comments != e.Mark.Comments) {
		return false // it moved this round: not idle (review I1)
	}
	if !prIdle(p, k, e) {
		return false
	}
	fv := readForm(p.Owned[k])
	return !(hasPraxis(fv.praxisRaw) && (hash12(string(fv.praxisRaw)) != e.PraxisSeen || e.Render < RenderEpoch))
}

// capDetail is AlarmCapOurs' detail.
func capDetail(limit int) string {
	return fmt.Sprintf("an open PR of ours is left out: PRs of ours and forms with work open fill all %d slots; raise config.max or close PRs", limit)
}
