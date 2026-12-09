package poll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// Two sources write forms other than their critic's own. The scout
// (model.SourceScout) writes the ledger outbox on its inputs form, and reads
// two outside forms through the core: the inputs form (the merge rule, ledger
// acks) and, read-only, the board's owner marks. Keel branches
// (model.SourceKeelBranches) write one child form per branch, minted by the
// core with a ChildLease lifetime, and read each child's holder-owned keys.
// Plugins cannot dial figaro, so the core does every such read and write,
// after checking the whole reply (ValidateForms), and only through
// form.Commit.

// writesChildren: the sources whose form writes are child forms only, under
// one rule set (child key, top-level keys, ChildWriteRefused, MaxChildren).
// The GitHub cache writes one child per tracked PR.
func writesChildren(src string) bool {
	return src == model.SourceKeelBranches || src == model.SourceGHCache
}

// InputsWriteKeys are the inputs-form keys a plugin may write.
var InputsWriteKeys = map[string]bool{"ledger_outbox": true}

var childKey = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

// ValidateForms refuses a reply whose form writes reach outside what the
// source may write, naming the first offence. Nothing of the reply is applied
// when it fails.
func ValidateForms(w *model.Critic, rep *plugin.Reply) error {
	if len(rep.Forms) == 0 {
		return nil
	}
	src := w.SourceName()
	// #165: only the GitHub cache writes a queue form; its queue writes are judged one by one when landed
	// (queueRefusal), so a refusal never refuses the reply.
	for i, fw := range rep.Forms {
		if fw.Queue != "" && src != model.SourceGHCache {
			return fmt.Errorf("form write %d: source %s may not write a queue form: reply refused", i, src)
		}
	}
	if src == model.SourceApprove {
		return validateApproveForms(w, rep)
	}
	if src == model.SourceOrgApprove {
		return validateOrgApproveForms(w, rep)
	}
	if src != model.SourceScout && !writesChildren(src) {
		return fmt.Errorf("source %s may not write other forms (%d form writes): reply refused", src, len(rep.Forms))
	}
	minted := map[string]bool{}
	for k := range w.Runtime.Children {
		minted[k] = true
	}
	for i, fw := range rep.Forms {
		where := fmt.Sprintf("form write %d", i)
		if fw.Queue != "" {
			continue // a queue write mints no child (#165)
		}
		if src == model.SourceScout {
			switch {
			case !fw.Inputs || fw.Key != "" || fw.Retire || len(fw.Unset) > 0:
				return fmt.Errorf("%s: the scout writes only its inputs form's outbox: reply refused", where)
			case w.InputsForm == "":
				return fmt.Errorf("%s: the critic has no inputs form: reply refused", where)
			}
			for k := range fw.Set {
				if !InputsWriteKeys[k] {
					return fmt.Errorf("%s may not set inputs key %q (allowed: ledger_outbox): reply refused", where, k)
				}
			}
			continue
		}
		for k := range fw.Expect {
			if k == "" || strings.ContainsAny(k, ".*") {
				return fmt.Errorf("%s may not expect %q (top-level keys only): reply refused", where, k)
			}
		}
		for _, k := range fw.ExpectAbsent {
			if k == "" || strings.ContainsAny(k, ".*") {
				return fmt.Errorf("%s may not expect %q (top-level keys only): reply refused", where, k)
			}
		}
		switch {
		case fw.Inputs || fw.Key == "":
			return fmt.Errorf("%s: %s writes only child forms (want a key): reply refused", where, src)
		case !childKey.MatchString(fw.Key):
			return fmt.Errorf("%s: child key %q is not [a-z0-9-], 1-100: reply refused", where, fw.Key)
		}
		switch {
		case fw.Keep && !fw.Retire:
			return fmt.Errorf("%s: keep without retire: reply refused", where)
		case fw.Unarchive && (fw.Retire || len(fw.Set) > 0 || len(fw.Unset) > 0 || len(fw.Expect) > 0 || len(fw.ExpectAbsent) > 0):
			return fmt.Errorf("%s: an unarchive of child %s writes nothing else: reply refused", where, fw.Key)
		case fw.Unarchive && minted[fw.Key]:
			return fmt.Errorf("%s: unarchive of child %s, which is live: reply refused", where, fw.Key)
		case fw.Unarchive && w.Runtime.ArchivedChildren[fw.Key].ID == "":
			return fmt.Errorf("%s: unarchive of child %s, which no retire kept: reply refused", where, fw.Key)
		case fw.Unarchive:
			minted[fw.Key] = true
			continue
		}
		mints := !minted[fw.Key] && !fw.Retire
		check := func(verb, k string) error {
			switch {
			case k == "" || strings.ContainsAny(k, ".*"):
				return fmt.Errorf("%s may not %s %q (top-level keys only): reply refused", where, verb, k)
			case model.ChildWriteRefused[k]:
				return fmt.Errorf("%s may not %s %q on child %s (owner or core key): reply refused", where, verb, k, fw.Key)
			case model.ChildMintOnly[k] && (verb != "set" || !mints):
				return fmt.Errorf("%s may not %s %q on child %s: only the write that mints the form sets it: reply refused", where, verb, k, fw.Key)
			}
			return nil
		}
		for k := range fw.Set {
			if err := check("set", k); err != nil {
				return err
			}
		}
		for _, k := range fw.Unset {
			if err := check("unset", k); err != nil {
				return err
			}
		}
		if fw.Retire {
			delete(minted, fw.Key)
		} else if len(fw.Set) > 0 {
			minted[fw.Key] = true
		}
	}
	if len(minted) > model.MaxChildren {
		return fmt.Errorf("%d child forms after this round (max %d): reply refused", len(minted), model.MaxChildren)
	}
	return nil
}

// commitOutbox merges a reply's ledger_outbox members into the inputs form's
// ledger_outbox object and writes it whole (a dotted key would be a flat decoy,
// jack-work/figaro#43): a member whose value is null is removed. Read, merged
// and written in one versioned Commit, so the owner's ledger_ack writes and
// the outbox never clobber each other.
func (p *Poller) commitOutbox(ctx context.Context, id string, set map[string]json.RawMessage) error {
	add := model.ObjectOf(set["ledger_outbox"])
	if len(add) == 0 {
		return nil
	}
	return p.Store.Commit(ctx, id, func(cur map[string]json.RawMessage, _ form.EbacState) (map[string]json.RawMessage, []string) {
		box := model.ObjectOf(cur["ledger_outbox"])
		for k, v := range add {
			if string(v) == "null" {
				delete(box, k)
			} else {
				box[k] = v
			}
		}
		next := model.MustJSON(box)
		if jsonEqual(cur["ledger_outbox"], next) {
			return nil, nil
		}
		return map[string]json.RawMessage{"ledger_outbox": next}, nil
	})
}

// landForms applies a validated reply's form writes, in order, renews the
// children's leases, then sends its pings. It stops at the first failed
// write: what landed stays recorded in runtime.children, so nothing is
// orphaned. Its error fails the round after the critic is saved.
func (p *Poller) landForms(ctx context.Context, w *model.Critic, rep *plugin.Reply) error {
	p.rewake(w, rep)
	src := w.SourceName()
	if w.SourceName() == model.SourceGoalBeat {
		// It writes no form (ValidateForms refuses any): its output is its pings.
		p.deliverGoalBeat(ctx, w, rep.Pings)
		return nil
	}
	if src != model.SourceScout && !writesChildren(src) && src != model.SourceApprove && src != model.SourceOrgApprove {
		return nil
	}
	var err error
	w.Runtime.FormsLanded = 0
	w.Runtime.QueueResults = nil
	queued := 0
	for _, fw := range rep.Forms {
		if fw.Queue != "" {
			queued++
			p.writeQueue(ctx, w, fw, queued) // first: a queue write goes nowhere else, whatever else it sets
		} else if fw.Inputs && src == model.SourceApprove {
			err = p.commitResults(ctx, w.InputsForm, fw.Set)
		} else if fw.Inputs && src == model.SourceOrgApprove {
			err = p.commitAsks(ctx, w.InputsForm, fw.Set)
		} else if fw.Inputs {
			err = p.commitOutbox(ctx, w.InputsForm, fw.Set)
		} else {
			err = p.writeChild(ctx, w, fw)
		}
		if errors.Is(err, errMoved) {
			// Not a failure: this write and the rest are redone next round
			// (the plugin reads forms_landed), against the seat's edit.
			fmt.Fprintf(p.Out, "%s: form write %s not landed: %v; it and the %d after it are redone next round\n", w.Name, describe(fw), err, len(rep.Forms)-int(w.Runtime.FormsLanded)-1)
			err = nil
			break
		}
		if err != nil {
			err = fmt.Errorf("%s: form write %s: %w", w.Name, describe(fw), err)
			break
		}
		w.Runtime.FormsLanded++
	}
	p.queueAlerts(ctx, w) // #165b: the day's skipped entries, once a day
	p.renewChildren(ctx, w)
	if err == nil {
		p.sendPings(ctx, w, rep.Pings)
	}
	return err
}

func describe(fw plugin.FormWrite) string {
	if fw.Inputs {
		return "inputs"
	}
	return "child " + fw.Key
}

// childKind marks a child form for anyone listing forms.
const childKind = "ebac.child"

func childName(w *model.Critic, key string) string { return "ebac-" + w.Name + "-" + key }

// errMoved: a child write's Expect no longer held (a seat edited the form
// after the core read it this round): nothing of it was written.
var errMoved = errors.New("the form moved since this round read it (expect)")

// commitForm writes set and unset on a form through form.Commit, only the keys
// whose value changed, and only while every expect key still holds the value
// it was read with (else nothing, errMoved): the check and the write are one
// versioned commit.
func (p *Poller) commitForm(ctx context.Context, id string, set map[string]json.RawMessage, unset []string, expect map[string]json.RawMessage, absent []string) error {
	if len(set) == 0 && len(unset) == 0 {
		return nil
	}
	moved, wrote := false, false
	err := p.Store.Commit(ctx, id, func(cur map[string]json.RawMessage, _ form.EbacState) (map[string]json.RawMessage, []string) {
		var out map[string]json.RawMessage
		var gone []string
		out, gone, moved = childPatch(cur, set, unset, expect, absent)
		wrote = len(out) > 0 || len(gone) > 0
		return out, gone
	})
	if err == nil && moved {
		return errMoved
	}
	if err == nil && wrote {
		p.countWrite()
	}
	return err
}

// childPatch is one commit's patch of a form now holding cur: the set keys
// whose value changed and the unset keys present, or nothing and moved when
// an expect key no longer holds its value (an absent key holds no value) or
// an expected-absent key is present.
func childPatch(cur, set map[string]json.RawMessage, unset []string, expect map[string]json.RawMessage, absent []string) (map[string]json.RawMessage, []string, bool) {
	for k, v := range expect {
		if !jsonEqual(cur[k], v) {
			return nil, nil, true
		}
	}
	for _, k := range absent {
		if _, ok := cur[k]; ok {
			return nil, nil, true
		}
	}
	out := map[string]json.RawMessage{}
	for k, v := range set {
		if !jsonEqual(cur[k], v) {
			out[k] = v
		}
	}
	var gone []string
	for _, k := range unset {
		if _, ok := cur[k]; ok {
			gone = append(gone, k)
		}
	}
	return out, gone, false
}

// writeChild lands one child write. A child is minted on its first write (name
// ebac-<critic>-<key>, system.ttl ChildLease) and kept in runtime.children; a
// child whose form is gone (lapsed or removed) is minted again. A retire
// renames it ebac-archived-<critic>-<key>, records it among the archived
// children (noteRetired) and stops renewing it, so its lease runs out: never a
// kill. A later write for that key with no live child brings the same form
// back (reuseArchived): an eviction and a re-admission never leave a copy.
func (p *Poller) writeChild(ctx context.Context, w *model.Critic, fw plugin.FormWrite) error {
	if fw.Unarchive {
		return p.unarchiveChild(ctx, w, fw.Key)
	}
	if reuseArchived(w, fw) {
		// Re-admitted: the retired form comes back with every key, then this
		// write lands on it (never a second copy).
		if err := p.unarchiveChild(ctx, w, fw.Key); err != nil {
			return err
		}
	}
	id := w.Runtime.Children[fw.Key]
	if id == "" {
		// #150 r2 B1: a child minted in a round whose own save was refused is
		// recorded with the refusal: write to it again, never mint a twin.
		if rec := p.Store.RecordedChild(w.FormID, fw.Key); rec != "" {
			id = rec
			if w.Runtime.Children == nil {
				w.Runtime.Children = map[string]string{}
			}
			w.Runtime.Children[fw.Key] = id
		}
	}
	if id == "" && fw.Retire {
		return nil // never minted: nothing to retire
	}
	for attempt := 0; ; attempt++ {
		if id == "" {
			if r, refused := p.Store.StateRefused(w.FormID); refused {
				// Fail closed (#150): the critic's last state write was refused,
				// so a child minted now would not be recorded and the next round
				// would mint it again. Known children are still written.
				fmt.Fprintf(p.Out, "%s: child %s NOT minted: the critic's last state write was refused at %s (fail closed until one lands): %s\n",
					w.Name, fw.Key, r.At.Format(time.RFC3339), model.FirstLine(r.Error))
				return nil
			}
			var err error
			if id, err = p.mint(ctx, childName(w, fw.Key)); err != nil {
				return fmt.Errorf("mint: %w", err)
			}
			if p.cost != nil {
				p.cost.Minted++
			}
			if w.Runtime.Children == nil {
				w.Runtime.Children = map[string]string{}
			}
			w.Runtime.Children[fw.Key] = id
			if err := p.commitForm(ctx, id, map[string]json.RawMessage{"kind": model.MustJSON(childKind),
				"parent_critic": model.MustJSON(w.Name), "parent_form": model.MustJSON(w.FormID)}, nil, nil, nil); err != nil {
				return err
			}
		}
		set := fw.Set
		if fw.Retire {
			set = map[string]json.RawMessage{}
			for k, v := range fw.Set {
				set[k] = v
			}
			set["name"] = model.MustJSON(model.ArchivedFormPrefix + w.Name + "-" + fw.Key)
		}
		expect, absent := fw.Expect, fw.ExpectAbsent
		if attempt > 0 {
			expect, absent = nil, nil // a fresh mint: nothing was read from it
		}
		err := p.commitForm(ctx, id, set, fw.Unset, expect, absent)
		if errors.Is(err, figaro.ErrFormGone) && attempt == 0 && !fw.Retire {
			id = "" // the child lapsed or was removed: mint it again
			continue
		}
		if err != nil {
			return err
		}
		if fw.Retire {
			if p.cost != nil {
				p.cost.Retired++
			}
			delete(w.Runtime.Children, fw.Key)
			p.Store.DropRecordedChild(w.FormID, fw.Key)
			if fw.Keep {
				// Renewed now, so its Until is its lease's true end (it leaves
				// the children: renewChildren renews it no more).
				if err := p.Fig.RenewLeases(ctx, []string{id}, model.ChildLease); err != nil {
					fmt.Fprintf(p.Out, "%s: archived child %s: lease: %v (kept until its last renewal's end)\n", w.Name, fw.Key, err)
				}
			}
			noteRetired(w, fw.Key, id, fw.Keep, time.Now().UTC())
		}
		return nil
	}
}

// unarchiveChild puts an archived child back among the children (a kept one,
// #71gg D1, or an evicted one re-admitted): renamed ebac-<critic>-<key>, its
// lease renewed, every key as it was. A form gone meanwhile is minted again,
// empty: the plugin finds its keys lost.
func (p *Poller) unarchiveChild(ctx context.Context, w *model.Critic, key string) error {
	a := w.Runtime.ArchivedChildren[key]
	if w.Runtime.Children == nil {
		w.Runtime.Children = map[string]string{}
	}
	err := p.commitForm(ctx, a.ID, map[string]json.RawMessage{"name": model.MustJSON(childName(w, key))}, nil, nil, nil)
	switch {
	case errors.Is(err, figaro.ErrFormGone):
		delete(w.Runtime.ArchivedChildren, key)
		return p.writeChild(ctx, w, plugin.FormWrite{Key: key, Set: map[string]json.RawMessage{}})
	case err != nil:
		return fmt.Errorf("unarchive: %w", err)
	}
	if err := p.Fig.RenewLeases(ctx, []string{a.ID}, model.ChildLease); err != nil {
		fmt.Fprintf(p.Out, "%s: unarchived child %s: lease: %v (renewed with the others)\n", w.Name, key, err)
	}
	w.Runtime.Children[key] = a.ID
	delete(w.Runtime.ArchivedChildren, key)
	return nil
}

// pruneArchived drops the archived children whose lease has ended (their
// forms lapsed): nothing is left to unarchive.
func pruneArchived(w *model.Critic, now time.Time) {
	for k, a := range w.Runtime.ArchivedChildren {
		if !now.Before(a.Until) {
			delete(w.Runtime.ArchivedChildren, k)
		}
	}
	if len(w.Runtime.ArchivedChildren) == 0 {
		w.Runtime.ArchivedChildren = nil
	}
}

// renewChildren keeps every live child's lease ChildLease long, with one list
// of the store for all of them; each child is renewed in its own round
// (RenewLeasesSpread), not every child every round.
func (p *Poller) renewChildren(ctx context.Context, w *model.Critic) {
	if len(w.Runtime.Children) == 0 {
		return
	}
	ids := make([]string, 0, len(w.Runtime.Children))
	for _, id := range w.Runtime.Children {
		ids = append(ids, id)
	}
	if err := p.Fig.RenewLeasesSpread(ctx, ids, model.ChildLease); err != nil {
		fmt.Fprintf(p.Out, "%s: child leases: %v\n", w.Name, err)
	}
}

// readOwned is each child's holder-owned keys (model.ChildOwnerKeys; for the
// GitHub cache model.GHCacheChildReadKeys, the keys seats edit) and its
// target-aria, read fresh each round. An unreadable child is skipped: its
// owner keys are not news this round.
func (p *Poller) readOwned(ctx context.Context, w *model.Critic) map[string]map[string]json.RawMessage {
	out := map[string]map[string]json.RawMessage{}
	keys := model.ChildOwnerKeys
	if w.SourceName() == model.SourceGHCache {
		keys = model.GHCacheChildReadKeys
	}
	for key, id := range w.Runtime.Children {
		f, err := p.Store.ReadForm(ctx, id)
		if err != nil {
			continue
		}
		m := map[string]json.RawMessage{}
		for _, k := range append([]string{"target-aria"}, keys...) {
			if v, ok := f.Keys[k]; ok {
				m[k] = v
			}
		}
		out[key] = m
	}
	return out
}

// MaxPings bounds one round's pings: a pass gone wrong must not flood a role.
const MaxPings = 10

var pingTo = regexp.MustCompile(`^@[0-9a-f]{8,32}$`)

// ValidatePings refuses a reply whose pings are not one short line to a role
// form, or more than MaxPings, or from a source other than the scout and keel
// branches.
func ValidatePings(w *model.Critic, rep *plugin.Reply) error {
	if len(rep.Pings) == 0 {
		return nil
	}
	src := w.SourceName()
	if src != model.SourceScout && src != model.SourceKeelBranches && src != model.SourceApprove && src != model.SourceOrgApprove && src != model.SourceGHCache && src != model.SourceGoalBeat {
		return fmt.Errorf("source %s may not ping roles: reply refused", w.SourceName())
	}
	if src == model.SourceGoalBeat {
		// A goal beat wakes only its seat's role, from the trusted config
		// (maintainer): never a role named on a seat-writable form (#137).
		for i, pg := range rep.Pings {
			if w.Maintainer == "" || pg.To != w.Maintainer {
				return fmt.Errorf("ping %d: a goal beat pings only its trusted maintainer: reply refused", i)
			}
		}
	}
	if src == model.SourceGHCache {
		// Sync alarms wake only the trusted maintainer (DESIGN 8): never
		// a role named on a seat-writable form.
		for i, pg := range rep.Pings {
			if w.Maintainer == "" || pg.To != w.Maintainer {
				return fmt.Errorf("ping %d: the GitHub cache pings only its trusted maintainer: reply refused", i)
			}
		}
	}
	if src == model.SourceApprove {
		for i, pg := range rep.Pings {
			if w.Requests == nil || pg.To != w.Requests.PingTo {
				return fmt.Errorf("ping %d: approve-requests pings only its configured role: reply refused", i)
			}
		}
	}
	if src == model.SourceOrgApprove {
		for i, pg := range rep.Pings {
			if w.OrgApprove == nil || w.OrgApprove.PingTo == "" || pg.To != w.OrgApprove.PingTo {
				return fmt.Errorf("ping %d: org-approve pings only its configured role: reply refused", i)
			}
		}
	}
	if len(rep.Pings) > MaxPings {
		return fmt.Errorf("%d pings in one round (max %d): reply refused", len(rep.Pings), MaxPings)
	}
	for i, pg := range rep.Pings {
		switch {
		case !pingTo.MatchString(pg.To):
			return fmt.Errorf("ping %d: to %q is not a role form @<hex>: reply refused", i, pg.To)
		case pg.Text == "" || len(pg.Text) > 400 || strings.ContainsAny(pg.Text, "\n\r"):
			return fmt.Errorf("ping %d: text must be one line of 1-400 bytes: reply refused", i)
		}
	}
	return nil
}

// sendPings delivers the pings to the roles' holders; a role nobody holds is
// skipped and said.
func (p *Poller) sendPings(ctx context.Context, w *model.Critic, pings []plugin.Ping) {
	send, holder := p.Send, p.Holder
	if send == nil {
		send = p.Fig.Send
	}
	if holder == nil {
		holder = p.RoleHasHolder
	}
	for _, pg := range pings {
		if !holder(ctx, pg.To) {
			fmt.Fprintf(p.Out, "%s: ping to %s skipped (no holder): %s\n", w.Name, pg.To, pg.Text)
			continue
		}
		if err := send(ctx, pg.To, pg.Text); err != nil {
			fmt.Fprintf(p.Out, "%s: ping to %s failed: %v\n", w.Name, pg.To, err)
		}
	}
}

// deliverGoalBeat sends a goal beat's ping and settles its state (#137): a
// delivered ping drops the deltas it carried; one that did not reach the
// seat (no holder, a failed send) keeps them and clears pinged_at, and a
// round is due again after the coalesce window. A dry run sends nothing.
func (p *Poller) deliverGoalBeat(ctx context.Context, w *model.Critic, pings []plugin.Ping) {
	st := w.Runtime.GoalBeat
	if p.DryRun {
		for _, pg := range pings {
			fmt.Fprintf(p.Out, "%s: DRY RUN: would ping %s: %s\n", w.Name, pg.To, pg.Text)
		}
		return
	}
	if len(pings) == 0 {
		return
	}
	send, holder := p.Send, p.Holder
	if send == nil {
		send = p.Fig.Send
	}
	if holder == nil {
		holder = p.RoleHasHolder
	}
	delivered := true
	for _, pg := range pings {
		if !holder(ctx, pg.To) {
			fmt.Fprintf(p.Out, "%s: ping to %s not delivered (no holder): kept for the next round\n", w.Name, pg.To)
			delivered = false
			continue
		}
		if err := send(ctx, pg.To, pg.Text); err != nil {
			fmt.Fprintf(p.Out, "%s: ping to %s failed: %v: kept for the next round\n", w.Name, pg.To, err)
			delivered = false
		}
	}
	st.GoalBeatDelivered(delivered)
	if !delivered && p.Rewake != nil {
		p.Rewake(w.Name, "goal-beat", time.Now().Add(model.GoalBeatCoalesce))
	}
}

// BoardReadKeys are the board form keys the scout reads, read-only: the
// owner marks the merge checklist needs (prs rows, then items).
var BoardReadKeys = []string{"prs", "items", "pr", "snapshot_at"}

// readBoard is the board form's BoardReadKeys.
func (p *Poller) readBoard(ctx context.Context, w *model.Critic) (map[string]json.RawMessage, error) {
	if w.BoardForm == "" {
		return nil, nil
	}
	f, err := p.Store.ReadForm(ctx, w.BoardForm)
	if err != nil {
		return nil, fmt.Errorf("board form %s: %w", w.BoardForm, err)
	}
	out := map[string]json.RawMessage{}
	for _, k := range BoardReadKeys {
		if v, ok := f.Keys[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

// readGoalBeat is a goal beat's round input (#137): its seat's goal list
// (the beat key of its inputs form, the seat's own role form; nothing else of
// that form) and the gh key of each listed PR's form on the GitHub cache it
// names (w.Cache), by cache child key. A listed PR the cache does not hold is
// absent from owned. Local forms only: never the forge.
func (p *Poller) readGoalBeat(ctx context.Context, w *model.Critic) (map[string]json.RawMessage, map[string]map[string]json.RawMessage, error) {
	if w.InputsForm == "" {
		return nil, nil, fmt.Errorf("%s: no inputs form (the seat's role form with %s.%s): set it in the trusted config", w.Name, model.GoalBeatListKey, model.GoalBeatListField)
	}
	if w.Cache == "" || w.GoalBeatRepo() == "" {
		return nil, nil, fmt.Errorf("%s: no cache or no repo (the GitHub cache critic whose PR forms it reads, discover_repo)", w.Name)
	}
	f, err := p.Store.ReadForm(ctx, w.InputsForm)
	if err != nil {
		return nil, nil, fmt.Errorf("inputs form %s: %w", w.InputsForm, err)
	}
	inputs := goalBeatInputs(f.Keys)
	list, _ := model.GoalList(inputs[model.GoalBeatListKey])
	if len(list) == 0 {
		return inputs, nil, nil
	}
	c, err := p.Store.LoadCritic(ctx, w.Cache)
	if err != nil {
		return nil, nil, fmt.Errorf("cache %s: %w", w.Cache, err)
	}
	if c.SourceName() != model.SourceGHCache {
		return nil, nil, fmt.Errorf("cache %s is %s, not %s", w.Cache, c.SourceName(), model.SourceGHCache)
	}
	owned, err := goalBeatOwned(list, w.GoalBeatRepo(), c.Runtime.Children, func(id string) (map[string]json.RawMessage, error) {
		cf, err := p.Store.ReadForm(ctx, id)
		if err != nil {
			return nil, err
		}
		return cf.Keys, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return inputs, owned, nil
}

// goalBeatInputs is the one member of the seat's role form a goal beat may
// read: {"beat": {"goal_prs": ...}}; nothing else of the form (N5).
func goalBeatInputs(keys map[string]json.RawMessage) map[string]json.RawMessage {
	var beat map[string]json.RawMessage
	if json.Unmarshal(keys[model.GoalBeatListKey], &beat) != nil {
		return map[string]json.RawMessage{}
	}
	v, ok := beat[model.GoalBeatListField]
	if !ok {
		return map[string]json.RawMessage{}
	}
	return map[string]json.RawMessage{model.GoalBeatListKey: model.MustJSON(map[string]json.RawMessage{model.GoalBeatListField: v})}
}

// goalBeatOwned is the gh key of each listed PR's cache form, by cache child
// key: a PR with no child form, a form gone between the listing and the read,
// or a form without gh is absent; the figaro daemon not answering fails the
// round (never a silent empty diff).
func goalBeatOwned(list []int, repo string, children map[string]string, read func(id string) (map[string]json.RawMessage, error)) (map[string]map[string]json.RawMessage, error) {
	keys := make([]string, 0, len(list))
	for _, n := range list {
		keys = append(keys, model.GHCachePRKey(repo, n))
	}
	return cacheGH(keys, children, read)
}

// cacheGH is the gh key of each named cache child (by child key), read from
// its live form: a key with no live child, a form gone between the listing
// and the read, or a form without gh is absent; the figaro daemon not
// answering fails the round.
func cacheGH(keys []string, children map[string]string, read func(id string) (map[string]json.RawMessage, error)) (map[string]map[string]json.RawMessage, error) {
	owned := map[string]map[string]json.RawMessage{}
	for _, key := range keys {
		id := children[key]
		if id == "" {
			continue
		}
		f, err := read(id)
		if err != nil {
			if figaro.Unavailable(err) {
				return nil, err
			}
			continue
		}
		if v, ok := f["gh"]; ok {
			owned[key] = map[string]json.RawMessage{"gh": v}
		}
	}
	return owned, nil
}

// readView is a view critic's round input (viewOwned) from the store.
func (p *Poller) readView(ctx context.Context, w *model.Critic, woken []string) (map[string]map[string]json.RawMessage, error) {
	return viewOwned(w, woken, func(name string) (*model.Critic, error) { return p.Store.LoadCritic(ctx, name) },
		func(id string) (map[string]json.RawMessage, error) {
			cf, err := p.Store.ReadForm(ctx, id)
			if err != nil {
				return nil, err
			}
			return cf.Keys, nil
		})
}

// viewOwned is the gh key of each of a view's PRs' entity forms on the
// GitHub cache it names (w.Cache), and of each woken PR (it joins the critic
// this round), by cache child key. A PR the cache does not hold is absent
// (the plugin reports it); a cache that is not a GitHub cache fails the
// round. Local forms only: never the forge.
func viewOwned(w *model.Critic, woken []string, load func(name string) (*model.Critic, error), read func(id string) (map[string]json.RawMessage, error)) (map[string]map[string]json.RawMessage, error) {
	c, err := load(w.Cache)
	if err != nil {
		return nil, fmt.Errorf("cache %s: %w", w.Cache, err)
	}
	if src := c.SourceName(); src != model.SourceGHCache {
		return nil, fmt.Errorf("cache %s is %s, not %s", w.Cache, src, model.SourceGHCache)
	}
	return cacheGH(viewKeys(w.PRs, woken), c.Runtime.Children, read)
}

// viewKeys are the cache child keys of a view's PRs and its woken PRs, each
// once, in order; a wake key that is not a PR is skipped.
func viewKeys(prs []model.PRRef, woken []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(r model.PRRef) {
		k := model.GHCachePRKey(r.Owner+"/"+r.Repo, r.Number)
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, r := range prs {
		add(r)
	}
	for _, s := range woken {
		if r, err := model.ParsePRRef(s); err == nil {
			add(r)
		}
	}
	return out
}

// readInputs is the critic's inputs form for the plugin: every top-level key
// but system and runtime (figaro 0.75's daemon-written keys).
func (p *Poller) readInputs(ctx context.Context, w *model.Critic) (map[string]json.RawMessage, error) {
	if w.InputsForm == "" {
		return nil, nil
	}
	f, err := p.Store.ReadForm(ctx, w.InputsForm)
	if err != nil {
		return nil, fmt.Errorf("inputs form %s: %w", w.InputsForm, err)
	}
	return inputKeys(f.Keys), nil
}

// inputKeys drops the keys a plugin never reads: system and runtime.
func inputKeys(keys map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range keys {
		if k != "system" && k != "runtime" {
			out[k] = v
		}
	}
	return out
}

// validateApproveForms: approve-requests writes one thing, the results of its
// requests on its inputs form: one inputs write, key requests only, each
// member exactly {"result": {...}}. Never a child form, an unset or a retire.
func validateApproveForms(w *model.Critic, rep *plugin.Reply) error {
	for i, fw := range rep.Forms {
		where := fmt.Sprintf("form write %d", i)
		switch {
		case !fw.Inputs || fw.Key != "" || fw.Retire || len(fw.Unset) > 0:
			return fmt.Errorf("%s: approve-requests writes only its inputs form's results: reply refused", where)
		case w.InputsForm == "":
			return fmt.Errorf("%s: the critic has no inputs form: reply refused", where)
		}
		for k, v := range fw.Set {
			if k != "requests" {
				return fmt.Errorf("%s may not set inputs key %q (allowed: requests): reply refused", where, k)
			}
			var members map[string]map[string]json.RawMessage
			if err := json.Unmarshal(v, &members); err != nil {
				return fmt.Errorf("%s: requests must be an object of {result}: reply refused", where)
			}
			for id, m := range members {
				if len(m) != 1 || m["result"] == nil {
					return fmt.Errorf("%s: request %q: only its result may be written: reply refused", where, id)
				}
			}
		}
	}
	return nil
}

// commitResults writes each request's result into the inputs form's requests
// object, member-wise, in one versioned Commit (a dotted key would be a flat
// decoy, jack-work/figaro#43): the requester's own fields are kept as they
// are, and a request that is gone or already has a result is left alone, so a
// result is written once and a decided request is never re-decided.
func (p *Poller) commitResults(ctx context.Context, id string, set map[string]json.RawMessage) error {
	var add map[string]map[string]json.RawMessage
	if err := json.Unmarshal(set["requests"], &add); err != nil || len(add) == 0 {
		return err
	}
	return p.Store.Commit(ctx, id, func(cur map[string]json.RawMessage, _ form.EbacState) (map[string]json.RawMessage, []string) {
		reqs := map[string]json.RawMessage{}
		if json.Unmarshal(cur["requests"], &reqs) != nil || reqs == nil {
			return nil, nil
		}
		changed := false
		for rid, m := range add {
			var r map[string]json.RawMessage
			if raw, ok := reqs[rid]; !ok || json.Unmarshal(raw, &r) != nil || r == nil || r["result"] != nil {
				continue // gone, not an object, or decided: left alone
			}
			r["result"] = m["result"]
			reqs[rid] = model.MustJSON(r)
			changed = true
		}
		if !changed {
			return nil, nil
		}
		return map[string]json.RawMessage{"requests": model.MustJSON(reqs)}, nil
	})
}

// org-approve writes asks on its inputs form (an elicitation board): key q,
// members q.oa-<pr>-<head7> only, asker fields only. The owner's fields
// (answer, elaborate) and every other q are never written.
var (
	orgAskID     = regexp.MustCompile(`^oa-[0-9]{1,8}-[0-9a-f]{7}$`)
	orgAskFields = map[string]bool{"ask": true, "context": true, "since": true, "default": true, "order": true, "status": true, "resolved": true}
	orgAskStatus = map[string]bool{"open": true, "done": true, "withdrawn": true}
)

// validateOrgApproveForms: one inputs write, key q only, each member an
// oa- id with asker fields only and a status the asker may set.
func validateOrgApproveForms(w *model.Critic, rep *plugin.Reply) error {
	for i, fw := range rep.Forms {
		where := fmt.Sprintf("form write %d", i)
		switch {
		case !fw.Inputs || fw.Key != "" || fw.Retire || len(fw.Unset) > 0:
			return fmt.Errorf("%s: org-approve writes only its board's asks: reply refused", where)
		case w.InputsForm == "":
			return fmt.Errorf("%s: the critic has no board (inputs form): reply refused", where)
		}
		for k, v := range fw.Set {
			if k != "q" {
				return fmt.Errorf("%s may not set board key %q (allowed: q): reply refused", where, k)
			}
			var members map[string]map[string]json.RawMessage
			if err := json.Unmarshal(v, &members); err != nil {
				return fmt.Errorf("%s: q must be an object of asks: reply refused", where)
			}
			for id, m := range members {
				if !orgAskID.MatchString(id) {
					return fmt.Errorf("%s: q id %q is not oa-<pr>-<head7>: reply refused", where, id)
				}
				for f, fv := range m {
					if !orgAskFields[f] {
						return fmt.Errorf("%s: q.%s: field %q is not the asker's: reply refused", where, id, f)
					}
					if f == "status" {
						var st string
						if json.Unmarshal(fv, &st) != nil || !orgAskStatus[st] {
							return fmt.Errorf("%s: q.%s: status %s is not open, done or withdrawn: reply refused", where, id, fv)
						}
					}
				}
			}
		}
	}
	return nil
}

// commitAsks merges the asks into the board's q, member by member and field
// by field, in one versioned Commit: the owner's fields and other askers' q
// are kept as they are (a dotted key would be a flat decoy, figaro#43).
func (p *Poller) commitAsks(ctx context.Context, id string, set map[string]json.RawMessage) error {
	var add map[string]map[string]json.RawMessage
	if err := json.Unmarshal(set["q"], &add); err != nil || len(add) == 0 {
		return err
	}
	return p.Store.Commit(ctx, id, func(cur map[string]json.RawMessage, _ form.EbacState) (map[string]json.RawMessage, []string) {
		return mergeAsks(cur["q"], add)
	})
}

// mergeAsks is commitAsks' pure part: the new q, or nil when nothing changed.
func mergeAsks(curQ json.RawMessage, add map[string]map[string]json.RawMessage) (map[string]json.RawMessage, []string) {
	q := map[string]json.RawMessage{}
	if len(curQ) > 0 && string(curQ) != "null" {
		if json.Unmarshal(curQ, &q) != nil || q == nil {
			return nil, nil // q is not an object: never clobber it
		}
	}
	changed := false
	for qid, fields := range add {
		m := map[string]json.RawMessage{}
		if raw, ok := q[qid]; ok {
			if json.Unmarshal(raw, &m) != nil || m == nil {
				continue // not an object: left alone
			}
		}
		for f, v := range fields {
			if string(m[f]) != string(v) {
				m[f] = v
				changed = true
			}
		}
		q[qid] = model.MustJSON(m)
	}
	if !changed {
		return nil, nil
	}
	return map[string]json.RawMessage{"q": model.MustJSON(q)}, nil
}

// MaxRewake bounds how far ahead a plugin may ask for a write-only round.
const MaxRewake = 10 * time.Minute

// rewake hands the plugin's timed wakes (Reply.Rewake: child key -> RFC 3339
// time) to the scheduler: the github cache's PR body renderer asks for one
// when a seat's body edit has not settled yet. A time unreadable, past or
// further than MaxRewake is dropped (the cadence round still comes).
func (p *Poller) rewake(w *model.Critic, rep *plugin.Reply) {
	if p.Rewake == nil || len(rep.Rewake) == 0 {
		return
	}
	now := time.Now()
	for key, at := range rep.Rewake {
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil || t.After(now.Add(MaxRewake)) {
			fmt.Fprintf(p.Out, "%s: rewake %s at %q: dropped\n", w.Name, key, at)
			continue
		}
		p.Rewake(w.Name, key, t)
	}
}
