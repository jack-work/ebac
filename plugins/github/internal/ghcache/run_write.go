package ghcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func (rd *roundRun) write() {
	rd.readDeep()
	cr := rd.create()
	rd.retireForms()
	rd.shedEnded()
	judgeFutile(rd.asked, rd.ents, rd.now, rd.sy.held)
	rd.finish(cr)
}

func (rd *roundRun) readDeep() {
	deep := rd.deep
	pageBudget := MaxPageAliasesPerRound // later thread pages, over every batch of this round (#116)
	batch := deepBatchOf(rd.prev.DeepBatch)
	var parts [][]Ref
	for i := 0; i < len(deep); i += batch {
		parts = append(parts, deep[i:min(i+batch, len(deep))])
	}
	slow := false
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		halves, partSlow := rd.readDeepPart(part, &pageBudget)
		slow = slow || partSlow
		if halves != nil {
			parts = append(halves, parts...)
		}
	}
	if len(deep) > 0 {
		next := min(DeepBatch, batch+1)
		if slow {
			next = max(1, batch/2)
		}
		if next != batch {
			rd.logf("deep read batch %d -> %d next round (a reply slower than %s: %v)", batch, next, forge.SlowReply, slow)
		}
		rd.r.State.DeepBatch = next
		if next == DeepBatch {
			rd.r.State.DeepBatch = 0
		}
	}
}

func (rd *roundRun) readDeepPart(part []Ref, pageBudget *int) (halves [][]Ref, slow bool) {
	ents := rd.ents
	aliases := repoAliases(part)
	redo := func(why string) {
		rd.logf("deep read of %d PR(s): %s (read again next round)", len(part), why)
		for _, ref := range part {
			kind := KindPR
			if ref.Issue {
				kind = KindIssue
			}
			if e := ents[keyOf(kind, ref.Repo, ref.N)]; e != nil {
				e.Redo = true
			}
		}
	}
	start := replyClock()
	data, errs, err := deepRead(rd.ctx, rd.gh, part)
	if replyClock().Sub(start) > forge.SlowReply {
		slow = true
	}
	if err != nil && errors.Is(err, forge.ErrTruncated) {
		// #121: GitHub cut the reply short. Halves answer sooner: ask
		// them (each may split again); one entity cut short is named and
		// read again next round, and the rest are written.
		if len(part) > 1 {
			mid := len(part) / 2
			rd.logf("deep read of %d PR(s): reply truncated: split into %d + %d", len(part), mid, len(part)-mid)
			return [][]Ref{part[:mid], part[mid:]}, slow
		}
		kind := KindPR
		if part[0].Issue {
			kind = KindIssue
		}
		redo(keyOf(kind, part[0].Repo, part[0].N) + ": reply truncated")
		return nil, slow
	}
	if err != nil {
		redo(err.Error())
		return nil, slow
	}
	miss, per, other := aliasErrs(errs, aliases)
	if other != nil {
		redo(other.Error())
		return nil, slow
	}
	var raw map[string]map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		redo("decode: " + err.Error())
		return nil, slow
	}
	for k := range miss {
		if notFoundKept(ents[k], k, rd.logf) {
			continue
		}
		rd.logf("%s: not found at the deep read: dropped", k)
		if e := ents[k]; e != nil && hasForm(rd.p, k, e) {
			rd.retire[k] = true
		}
		delete(ents, k)
	}
	items := rd.deepItems(aliases, raw)
	// Review threads past the first page (#116): read by cursor, bounded.
	pageThreads(rd.ctx, rd.gh, items, pageBudget, rd.now, rd.logf)
	// Our comments deeper in a long thread than its newest ThreadLast: read
	// whole once per count, so a seat can edit ours wherever it sits.
	if rd.p.Ours != "" {
		rd.sy.oursThreads(items)
	}
	for _, it := range items {
		rd.writeEntity(it, per[it.k])
	}
	return nil, slow
}

func (rd *roundRun) deepItems(aliases map[string]string, raw map[string]map[string]json.RawMessage) []deepItem {
	var items []deepItem
	for alias, repo := range aliases {
		for name, node := range raw[alias] {
			if len(node) == 0 || string(node) == "null" {
				continue
			}
			// An issue is read as a PR with no PR-only parts (asPR), and
			// its gh carries only what an issue has (GHOfIssue).
			var k string
			var pr *PR
			var g GH
			var mark Mark
			var isIssue bool
			if strings.HasPrefix(name, "i") {
				var is Issue
				if err := json.Unmarshal(node, &is); err != nil {
					rd.logf("%s.%s: decode: %v (read again next round)", alias, name, err)
					continue
				}
				k, pr, g, mark, isIssue = IssueKey(repo, is.Number), is.asPR(), GHOfIssue(&is), is.Mark(), true
			} else {
				pr = &PR{}
				if err := json.Unmarshal(node, pr); err != nil {
					rd.logf("%s.%s: decode: %v (read again next round)", alias, name, err)
					continue
				}
				k, g, mark = ChildKey(repo, pr.Number), GHOf(pr), pr.Mark()
			}
			e := rd.ents[k]
			if e == nil {
				continue
			}
			items = append(items, deepItem{k: k, e: e, pr: pr, g: g, mark: mark, issue: isIssue})
		}
	}
	return items
}

func (rd *roundRun) writeEntity(it deepItem, errs []string) {
	p, now, sy := rd.p, rd.now, rd.sy
	k, e, pr, g, mark := it.k, it.e, it.pr, it.g, it.mark
	// A long thread left unread whole (the round's MaxFullThreads spent)
	// reads the entity again next round.
	e.Mark, e.DeepAt, e.MarkAt, e.State, e.Redo, e.NotFound, e.ChecksMoved = mark, now, now, pr.State, it.again, 0, false
	e.Epoch = DeepEpoch
	e.Unsettled = e.Kind != KindIssue && pr.State == "OPEN" && (pr.Mergeable == "UNKNOWN" || pr.MergeSt == "UNKNOWN")
	_, held := p.Children[k]
	fv := rd.forms[k]
	if p.Owned != nil && held && fv == nil {
		// The core could not read the form: writing it blind could
		// clobber a seat's edit. Read and written next round.
		e.Redo = true
		rd.logf("%s: form unreadable this round: not written", k)
		return
	}
	g, notes := sy.entity(k, e, pr, g, fv)
	pb := sy.prbody(k, e, pr, g, fv)
	mr := sy.mergeReady(k, e, pr, g, fv)
	if fv != nil {
		e.MergeIn = ""
		if len(fv.mergeRaw) > 0 { // only a form with a merge key costs state (#71s bound)
			e.MergeIn = hash12(string(fv.mergeRaw))
		}
	}
	var wantSet json.RawMessage
	var shown map[string]any
	if fv != nil && (len(fv.want.New) > 0 || len(e.CommentNew) > 0) {
		author := ""
		if pr.Author != nil {
			author = pr.Author.Login
		}
		kind := "pr"
		if e.Kind == KindIssue {
			kind = "issue"
		}
		wantSet, shown = sy.comments(k, e, model.GHEntity{Repo: e.Repo, Kind: kind, N: e.N, Author: author}, pr.ID, fv.want)
	}
	fw, digest, final := entityWrite(k, pr, g, append(errs, notes...), e, now, p.Ours, p.Reviewers, shown)
	if wantSet != nil {
		fw.Set["want"] = wantSet
		digest += "+want"
	}
	if pb.body != nil {
		fw.Set["body"] = pb.body
		digest += "+body:" + hash12(string(pb.body))
	}
	if mr != nil {
		fw.Set["merge_ready"] = mr
		digest += "+merge:" + hash12(string(mr))
	}
	if pb.prbody != nil {
		fw.Set["prbody"] = pb.prbody
		digest += "+prbody:" + hash12(string(pb.prbody))
	}
	e.Pend.RO = roHash(&final)
	if digest != e.Digest || !held || rd.forced[k] || (fv != nil && !sameJSON(fv.ghRaw, fw.Set["gh"])) {
		if fv != nil {
			expectAsRead(&fw, fv)
		}
		rd.r.Forms = append(rd.r.Forms, fw)
		e.Digest = digest
	}
}

// expectAsRead: every key this write overwrites must still be as the core
// read it, including absent (a seat creating it meanwhile moved the form).
func expectAsRead(fw *plugin.FormWrite, fv *formView) {
	fw.Expect = map[string]json.RawMessage{}
	if len(fv.ghRaw) > 0 {
		fw.Expect["gh"] = fv.ghRaw
	} else {
		fw.ExpectAbsent = append(fw.ExpectAbsent, "gh")
	}
	if len(fv.syncRaw) > 0 {
		fw.Expect["sync"] = fv.syncRaw
	} else {
		fw.ExpectAbsent = append(fw.ExpectAbsent, "sync")
	}
	if _, ok := fw.Set["want"]; ok {
		fw.Expect["want"] = fv.want.raw
	}
	for key, raw := range map[string]json.RawMessage{"body": fv.bodyRaw, "prbody": fv.prbodyRaw} {
		if _, ok := fw.Set[key]; !ok {
			continue
		}
		if len(raw) > 0 {
			fw.Expect[key] = raw
		} else {
			fw.ExpectAbsent = append(fw.ExpectAbsent, key)
		}
	}
}

// create: the creations asked on the register (create.go). The round's whole
// child set must stay within the cap: creations get the slots the held forms
// and this round's entity mints leave (less its retires).
func (rd *roundRun) create() *creator {
	p, r := rd.p, &rd.r
	planned := 0
	for _, f := range r.Forms {
		if _, held := p.Children[f.Key]; !held && !f.Retire {
			planned++
		}
	}
	written := map[string]bool{}
	for _, f := range r.Forms {
		written[f.Key] = true
	}
	for k := range rd.retire {
		if _, held := p.Children[k]; held && !written[k] {
			planned-- // a slot freed, unless the same round writes the form again
		}
	}
	cr := &creator{s: rd.sy, st: &r.State, p: p, reg: map[string]any{}, planned: planned}
	rd.capAlarms(cr)
	for _, fw := range cr.issues(p.PraxisNew) {
		// A mint of a form this round writes anyway is folded into that write
		// (two writes of one new child would set praxis twice).
		merged := false
		for i := range r.Forms {
			if r.Forms[i].Key == fw.Key && !r.Forms[i].Retire {
				for k, v := range fw.Set {
					if _, has := r.Forms[i].Set[k]; !has || k == "praxis" {
						r.Forms[i].Set[k] = v
					}
				}
				r.Forms[i].ExpectAbsent = append(r.Forms[i].ExpectAbsent, "praxis")
				merged = true
			}
		}
		if !merged {
			r.Forms = append(r.Forms, fw)
		}
	}
	// Pull requests asked on the register (prnew.go): a mint of a form this
	// round writes anyway is folded into that write.
	cr.driftAlarms()
	for _, fw := range append(cr.prs(p.PRNew), cr.imports(p.Import, rd.ents, rd.forms)...) {
		merged := false
		for i := range r.Forms {
			if r.Forms[i].Key == fw.Key && !r.Forms[i].Retire {
				for k, v := range fw.Set {
					if _, has := r.Forms[i].Set[k]; !has {
						r.Forms[i].Set[k] = v
					}
				}
				r.Forms[i].ExpectAbsent = append(r.Forms[i].ExpectAbsent, fw.ExpectAbsent...)
				merged = true
			}
		}
		if !merged {
			r.Forms = append(r.Forms, fw)
		}
	}
	return cr
}

func (rd *roundRun) capAlarms(cr *creator) {
	capr := rd.capr
	limit := capr.limit
	for _, k := range capr.explicitWaiting {
		cr.regAlarm(AlarmExplicitWaiting, k, map[string]any{"max": limit,
			"detail": "asked by an explicit rule, but PRs of ours, other explicit numbers and forms with work open fill every slot (#71gg D2 tiers): raise config.max or narrow the rules"})
	}
	if capr.over > 0 {
		cr.regAlarm(AlarmCapOver, "forms", map[string]any{"max": limit, "over": capr.over,
			"detail": fmt.Sprintf("%d forms that may not leave (PRs of ours, explicit numbers, work open) are past max %d: raise config.max", capr.over, limit)})
	}
	for _, k := range capr.oursWaiting {
		cr.regAlarm(AlarmCapOurs, k, map[string]any{"max": limit, "detail": capDetail(limit)})
	}
	for _, a := range rd.idleAlarms {
		cr.regAlarm(AlarmIdleLease, a[0], map[string]any{"detail": a[1]})
	}
	if rd.crowded {
		cr.regAlarm(AlarmIssuesCrowding, "prs", map[string]any{"prs": capr.prsHeld, "our_issues": capr.ourHeld, "max": limit,
			"detail": fmt.Sprintf("issues crowding PRs (%d our issues open): only %d PRs tracked; close or merge our issues, or narrow the rules", capr.ourHeld, capr.prsHeld)})
	}
}

func (rd *roundRun) retireForms() {
	p, r, retire := rd.p, &rd.r, rd.retire
	for k := range r.State.OurIssues {
		if rd.ents[k] == nil {
			delete(r.State.OurIssues, k)
		}
	}
	for k := range r.State.OurIssues {
		delete(retire, k) // ours: enrolled (an adopt may have found a form minted in a round whose state was lost)
	}
	for k := range retire {
		if _, held := p.Children[k]; held { // never minted: nothing to retire
			ii := r.State.IdleIssues[k]
			keep := ii != nil && ii.Entity != nil && !ii.Back // an idle issue of ours: archived whole, kept (#71gg D1)
			r.Forms = append(r.Forms, plugin.FormWrite{Key: k, Retire: true, Keep: keep})
		}
	}
	r.Forms = append(r.Forms, rootsWrites(p, rd.roots, retire)...)
}

// shedEnded: an ended entity (closed, merged or no longer matching) keeps its
// form for ClosedTTL as a read-only mirror: its write path is shed, so the
// runtime holds only what its lifetime needs (#71s). Back from its end, it is
// read deep for a new base (no-base in judgeForm).
func (rd *roundRun) shedEnded() {
	forms := rd.forms
	for k, e := range rd.ents {
		switch {
		case e.EndedAt.IsZero():
			e.Ended = nil
		case e.shown != nil:
			e.Ended = e.shown
		case e.Ended == nil && forms[k] != nil && forms[k].gh != nil:
			e.Ended = mirrorOf(forms[k].gh)
		}
		e.shown = nil
		if !e.EndedAt.IsZero() {
			e.shed()
		}
	}
}

func (rd *roundRun) finish(cr *creator) {
	p, r, ents, sy, now := rd.p, &rd.r, rd.ents, rd.sy, rd.now
	r.Track = trackOf(ents)
	boundState(r, sy)
	r.Rewake = sy.rewakes
	r.Pings = sy.pings(p.Critic)
	r.Telemetry.finish(now, len(ents), len(rd.due), rd.doSearch, rd.inSearch, rd.due, r.Forms, sy)
	sort.Slice(r.Forms, func(i, j int) bool { return r.Forms[i].Key < r.Forms[j].Key })
	head, rest := cacheWrites(p, ents, rd.idled, r.Forms, rd.logf)
	r.Forms = append(head, rest...)
	for _, f := range r.Forms {
		r.State.Wrote = append(r.State.Wrote, f.Key)
	}
	// The queue writes last (#165): never counted among the child writes (State.Wrote), and a child write
	// that does not land stops them too; queueStep writes each again until the core answers it.
	r.Forms = append(r.Forms, cr.queued...)
	// the August merge signal (confess.go): its queue writes follow the same rule
	cw, cn := confessRound(sy.merged, func(repo string, n int) (json.RawMessage, bool) { return sy.praxisAncestor(repo)(n) },
		&r.State, p.Critic, p.Maintainer, p.QueueResults, now)
	r.Forms = append(r.Forms, cw...)
	for field, detail := range cn {
		cr.regAlarm(AlarmConfess, field, map[string]any{"detail": detail})
	}
	rd.logf("%s", stateLine(r, p))
	// The register, last: its state-headroom alarm reads the round's
	// completed state (#71gg review r2 B3), raised while less than the
	// headroom is left or when an issue retire was refused for it, cleared
	// otherwise (the register's alarms are rebuilt every round).
	for k, rule := range rd.unresolved {
		cr.regAlarm(AlarmUnresolved, k, map[string]any{"rule": rule,
			"detail": "a rule lists this number, and GitHub has no issue or pull request with it: dropped; remove it from the rule (#124)"})
	}
	if n := len(mustJSON(r.State)) + len(mustJSON(r.Track)); n > MaxState-IdleIssueMargin {
		cr.regAlarm(AlarmStateHeadroom, "state", map[string]any{"max": MaxState, "headroom": IdleIssueMargin,
			"detail": "the cache's state is within its headroom of the bound, or an issue of ours could not be retired for a PR of ours for it: close finished issues of ours, or move praxis snapshots out of the state (#71gg)"})
	}
	if h := hash12(string(mustJSON(cr.reg))); h != r.State.RegHash {
		r.Register, r.State.RegHash = cr.reg, h
	}
	rd.logf("%d tracked, %d head move(s), %d due, search %v, %d deep, %d form write(s)", len(ents), len(rd.headMoved), len(rd.due), rd.doSearch, len(rd.deep), len(r.Forms))
}
