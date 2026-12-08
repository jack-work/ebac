package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jack-work/ebac/sdk/prdelta"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/brief"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// Plugin translates GitHub pull requests: threads, reviews and PR comments
// become the critic's snapshot, its events and its inbox, and authorized
// posts go to the forge. It is the github-pr half of ebac-gh.
type Plugin struct {
	// GH, when set, is used as is (tests); otherwise each request builds a
	// client from the core's --gh/--host and the critic's host.
	GH *forge.GH
}

func (pl Plugin) client(req plugin.Request) *forge.GH {
	gh := pl.GH
	if gh == nil {
		gh = forge.NewGH(req.GH, req.Host)
	}
	if req.Critic.Host != "" {
		gh.Host = req.Critic.Host
	}
	return gh
}

func (pl Plugin) Handle(ctx context.Context, req plugin.Request) (*plugin.Reply, error) {
	gh := pl.client(req)
	me := req.Me
	rep := &plugin.Reply{}
	if me == "" {
		if m, err := gh.Whoami(ctx); err == nil {
			me, rep.Me = m, m
		}
	}
	switch req.Op {
	case plugin.OpRound:
		round(ctx, gh, req, me, rep)
		rep.Logf("%s: %s", req.Critic.Name, gh.Spent())
	case plugin.OpPost:
		rep.Posts = map[string]*model.Post{}
		for id, post := range req.Posts {
			sendPost(ctx, gh, &req.Critic, req.Snapshot, me, id, post)
			rep.Posts[id] = post
		}
		rep.Logf("%s: posts %d: %s", req.Critic.Name, len(req.Posts), gh.Spent())
	case plugin.OpBrief:
		rep.Brief = brief.BuildBrief(&req.Critic, req.Snapshot, plugin.Unwire(req.Pending), me, req.Retry)
	default:
		return nil, fmt.Errorf("op %q not supported", req.Op)
	}
	rep.Spend = gh.Spent().Budget() // every op that asked the forge, posts included
	return rep, nil
}

// A PR the forge says does not exist (deleted, or its repository renamed or
// gone) on prGoneAfter consecutive rounds is gone. Closed and merged PRs are
// not gone: they take the grace path to archival.
const prGoneAfter = 3

var prGone = regexp.MustCompile(`Could not resolve to a (PullRequest|Repository)|\bnot found\b|\(HTTP 404\)`)

// retireGone marks each gone PR, stops polling it and wakes the seat once; a
// critic with no PR left stops.
func retireGone(rep *plugin.Reply, w *model.Critic, gone []model.PRRef, errs map[model.PRKey]string) {
	now := time.Now().UTC().Format(time.RFC3339)
	keep := w.PRs[:0]
	isGone := map[model.PRKey]bool{}
	for _, r := range gone {
		isGone[r.Key()] = true
	}
	for _, r := range w.PRs {
		if !isGone[r.Key()] {
			keep = append(keep, r)
		}
	}
	w.PRs = keep
	var names []string
	for _, r := range gone {
		k := r.Key()
		names = append(names, string(k))
		delete(w.Runtime.GoneStreak, string(k))
		if !slices.Contains(w.Runtime.GoneRetired, string(k)) {
			w.Runtime.GoneRetired = append(w.Runtime.GoneRetired, string(k))
		}
		action := "this PR is no longer polled. If it moved (repo renamed or PR recreated), make a NEW critic for it: never repoint this one."
		if len(w.PRs) == 0 {
			action = "polling stopped. Delete this form and the critic (ebac rm --critic " + w.Name + " --purge); a moved PR needs a NEW critic."
		}
		rep.Gone = append(rep.Gone, plugin.Gone{Key: "pr:" + model.PrFormKey(k), Resource: "pull request " + string(k),
			Since: now, Error: errors.New(errs[k]).Error(), Action: action})
	}
	if len(w.PRs) == 0 {
		w.Runtime.Stopped = true
		w.Runtime.StopReason = "every pull request is gone: " + strings.Join(names, ", ")
	}
	rep.Wake = append(rep.Wake, fmt.Sprintf("ebac %s: %s gone (not found on %d consecutive rounds). The form's key gone says what to do.",
		w.Name, strings.Join(names, ", "), prGoneAfter))
}

// clock is read's time (tests set it).
var clock = time.Now

// editSlack moves the next round's edits watermark back from this round's
// start: a comment GitHub stamps a little before our clock is still asked.
const editSlack = 2 * time.Minute

// probeFrom is the PR count from which a cheap probe (1 point for the whole
// set) before the full read pays: a full read of one PR also costs 1 point.
const probeFrom = 3

// FrozenAfter is the run of failed rounds that wakes the seat once (#97).
const FrozenAfter = 2

// frozenWake is the one wake a run of failed rounds sends: at the
// FrozenAfter-th failure in a row, never before or after (#97: a frozen
// snapshot refuses replies to newer threads and sees nothing new; it must
// not stay silent, nor page every round).
func frozenWake(w *model.Critic, name string) string {
	if w.Runtime.ConsecutiveFailures != FrozenAfter {
		return ""
	}
	return fmt.Sprintf("%s: %d rounds in a row failed, the snapshot is frozen at %s (replies to threads opened since are refused): %s",
		name, w.Runtime.ConsecutiveFailures, frozenAt(w), w.Runtime.LastError)
}

// frozenAt is when the critic last read its PRs, or "never".
func frozenAt(w *model.Critic) string {
	if w.Runtime.LastSuccess.IsZero() {
		return "never"
	}
	return w.Runtime.LastSuccess.UTC().Format(time.RFC3339)
}

// read is the round's PR states, w.PRs order: one aliased probe of every PR,
// the review-thread comments edited since the last round (REST, per PR),
// then one aliased full read of only the PRs whose fingerprint moved, that
// had a thread comment edited, or that the previous snapshot lacks or read
// partially. An unmoved, unedited PR carries its previous state, however long
// (#84: no periodic full read). When the edits cannot be read (no watermark
// yet, a REST error) every PR is read in full.
func read(ctx context.Context, gh *forge.GH, w *model.Critic, prev *model.Snapshot, rep *plugin.Reply) ([]*model.PRState, []error) {
	now := clock().UTC()
	before := gh.Spent()
	gh.SetPRBatch(w.Runtime.PRBatch)
	gh.SetProbeBatch(w.Runtime.ProbeBatch)
	defer func() {
		// #121: a reply slower than forge.SlowReply halves the next round's
		// batch of that read (the probe and the full read apart); a round
		// without one grows it back a step.
		w.Runtime.PRBatch = nextBatch(rep, w.Name, "full-read", w.Runtime.PRBatch, gh.NextPRBatch(), forge.PRBatch, gh)
		w.Runtime.ProbeBatch = nextBatch(rep, w.Name, "probe", w.Runtime.ProbeBatch, gh.NextProbeBatch(), forge.ProbeBatch, gh)
		// #97: a batch GitHub timed out was split; say so, so a growing
		// critic's timeouts show before they freeze its snapshot.
		if s := gh.Spent(); s.Splits > before.Splits {
			rep.Logf("%s: %d GraphQL batch(es) split after a server timeout (depth %d)", w.Name, s.Splits-before.Splits, s.SplitDepth)
		}
	}()
	if len(w.PRs) < probeFrom {
		sts, errs := gh.FetchPRs(ctx, w.PRs)
		w.Runtime.Probe, w.Runtime.EditsSince = nil, nil
		return sts, errs
	}
	fps, perrs := gh.ProbePRs(ctx, w.PRs)
	edited, eerr := editedThreads(ctx, gh, w)
	sts := make([]*model.PRState, len(w.PRs))
	errs := make([]error, len(w.PRs))
	var ask []model.PRRef
	var at []int
	nEdited := 0
	for i, ref := range w.PRs {
		key := string(ref.Key())
		if perrs[i] != nil {
			errs[i] = perrs[i]
			continue
		}
		var old *model.PRState
		if prev != nil {
			old = prev.PRs[ref.Key()]
		}
		if edited[ref.Key()] {
			nEdited++
		}
		if eerr == nil && !edited[ref.Key()] && old != nil && old.Complete && w.Runtime.Probe[key] == fps[i] {
			sts[i] = old
			continue
		}
		ask = append(ask, ref)
		at = append(at, i)
	}
	// #108: a PR the last round deferred (no probe recorded) is read first,
	// so a round over the budget never starves the same PRs.
	sort.SliceStable(at, func(a, b int) bool {
		_, pa := w.Runtime.Probe[string(w.PRs[at[a]].Key())]
		_, pb := w.Runtime.Probe[string(w.PRs[at[b]].Key())]
		return !pa && pb
	})
	// Defer BEFORE the fetch what the budget would defer after it: a PR's full read is estimated from its previous
	// state, and once the estimates pass fullReadBudget the rest carry their previous state unread (no probe, so they
	// are read first next round). The check after the fetch stays for a PR that grew, and for a PR new this round
	// (no previous state, so no estimate).
	ask = ask[:0]
	keep := at[:0]
	est, early := 0, 0
	unread := map[int]bool{}
	for _, i := range at {
		old := prevOf(prev, w.PRs[i])
		if old != nil && len(keep) > 0 && est+stateBytes(old) > fullReadBudget {
			sts[i] = old
			unread[i] = true
			early++
			continue
		}
		if old != nil {
			est += stateBytes(old)
		}
		keep = append(keep, i)
		ask = append(ask, w.PRs[i])
	}
	at = keep
	got, gerrs := gh.FetchPRs(ctx, ask)
	probe := map[string]string{}
	for i, ref := range w.PRs {
		if sts[i] != nil && !unread[i] {
			probe[string(ref.Key())] = fps[i]
		}
	}
	used, deferred := 0, early
	for k, i := range at {
		if gerrs[k] == nil && got[k] != nil {
			old := prevOf(prev, w.PRs[i])
			n := stateBytes(got[k])
			if used > 0 && used+n > fullReadBudget && old != nil {
				// Over the budget: carry the previous state, record no
				// probe, so the next round reads it first.
				sts[i] = old
				deferred++
				continue
			}
			used += n
		}
		sts[i], errs[i] = got[k], gerrs[k]
		if gerrs[k] == nil {
			probe[string(w.PRs[i].Key())] = fps[i]
		}
	}
	if deferred > 0 {
		rep.Logf("%s: deferred %d full read(s) to the next round: %d bytes read in full, budget %d", w.Name, deferred, used, fullReadBudget)
	}
	w.Runtime.Probe = probe
	// The watermark moves when this round saw every edit since it: the edits
	// were read, or every PR was read in full without an error (a first round,
	// or one whose edits read failed).
	readAll := len(ask) == len(w.PRs)
	for _, err := range errs {
		if err != nil {
			readAll = false
		}
	}
	if eerr == nil || readAll {
		since := now.Add(-editSlack)
		w.Runtime.EditsSince = &since
	}
	if eerr == nil {
		rep.Logf("%s: %d PR(s) probed, %d with an edited thread comment, %d read in full", w.Name, len(w.PRs), nEdited, len(ask))
	} else {
		rep.Logf("%s: %d PR(s) probed, edits unknown (%v): %d read in full", w.Name, len(w.PRs), eerr, len(ask))
	}
	return sts, errs
}

// nextBatch logs a batch size change and is the size to carry (0 at the cap).
func nextBatch(rep *plugin.Reply, name, what string, cur, next, cap int, gh *forge.GH) int {
	if cur <= 0 || cur > cap {
		cur = cap
	}
	if next != cur {
		rep.Logf("%s: %s batch %d -> %d PR(s) next round (slowest GraphQL reply %s)", name, what, cur, next, gh.Slowest().Round(100*time.Millisecond))
	}
	if next == cap {
		return 0
	}
	return next
}

// prevOf is the previous round's state of ref, or nil.
func prevOf(prev *model.Snapshot, ref model.PRRef) *model.PRState {
	if prev == nil {
		return nil
	}
	return prev.PRs[ref.Key()]
}

// stateBytes is a PR state's size on the wire.
func stateBytes(st *model.PRState) int {
	b, err := json.Marshal(st)
	if err != nil {
		return 0
	}
	return len(b)
}

// errNoWatermark: the critic has never read the edits (a first round, or
// state from before #84), so it cannot tell an unedited PR.
var errNoWatermark = errors.New("no edits watermark")

// editedThreads is the critic's PRs with a review-thread comment created or
// edited since its watermark: one REST call per PR.
func editedThreads(ctx context.Context, gh *forge.GH, w *model.Critic) (map[model.PRKey]bool, error) {
	if w.Runtime.EditsSince == nil {
		return nil, errNoWatermark
	}
	out := map[model.PRKey]bool{}
	for _, ref := range w.PRs {
		edited, err := gh.ReviewCommentEdited(ctx, ref, *w.Runtime.EditsSince)
		if err != nil {
			return nil, err
		}
		if edited {
			out[ref.Key()] = true
		}
	}
	return out, nil
}

func round(ctx context.Context, gh *forge.GH, req plugin.Request, me string, rep *plugin.Reply) {
	w := &req.Critic
	rep.Critic = w
	name := w.Name

	// --- hard stops, checked before we spend an API call ---
	if reason := w.HardStop(); reason != "" {
		w.Runtime.Stopped, w.Runtime.StopReason = true, reason
		rep.Logf("%s: stopping — %s", name, reason)
		rep.Done, rep.Archive = true, true
		return
	}

	// --- a cache-driven critic (#107): the woken PRs join it; no discovery ---
	woken := wokenPRs(w, req.Wake, rep)

	// --- discovery: keep the PR set live ---
	if w.DiscoverRepo != "" && !w.CacheDriven() {
		refs, derr := gh.ListPRs(ctx, w.DiscoverRepo, w.DiscoverAuthor, "open", 100)
		if derr != nil {
			// Discovery failure must not look like "no PRs match".
			rep.Logf("%s: discovery failed (retained %d known PRs): %v", name, len(w.PRs), derr)
		} else {
			added := 0
			for _, r := range refs {
				if w.AddPR(r) {
					added++
				}
			}
			if added > 0 {
				rep.Logf("%s: discovery added %d PR(s)", name, added)
			}
		}
	}

	if len(w.PRs) == 0 {
		w.Runtime.LastError = "critic has no pull requests"
		rep.Logf("%s: no PRs in scope", name)
		rep.Done = true
		return
	}

	// --- fetch ---
	prev := req.Snapshot
	next := &model.Snapshot{
		Critic: name, Round: w.Runtime.Round, TakenAt: time.Now().UTC(),
		PRs: map[model.PRKey]*model.PRState{}, Complete: true,
	}
	var fetchErrs []string
	var gone []model.PRRef
	var sts []*model.PRState
	var errs []error
	var carried []bool
	if w.CacheView() {
		// A view: every PR from the cache's entity forms; the forge is never asked.
		sts, errs, carried = viewRead(w, req.Owned, prev, rep)
	} else {
		sts, errs, carried = readSome(ctx, gh, w, prev, woken, rep)
	}
	for i, ref := range w.PRs {
		st, ferr := sts[i], errs[i]
		if carried != nil && carried[i] {
			// Not read this round (a sibling's wake): its gone streak neither
			// advances nor resets (#107 ruling b); a PR never read yet waits
			// for its own wake or the cadence round.
			if st != nil {
				if !st.Complete {
					next.Complete = false
				}
				next.PRs[st.Key] = st
			}
			continue
		}
		if ferr != nil && prGone.MatchString(ferr.Error()) {
			if w.Runtime.GoneStreak == nil {
				w.Runtime.GoneStreak = map[string]int{}
			}
			w.Runtime.GoneStreak[string(ref.Key())]++
			if w.Runtime.GoneStreak[string(ref.Key())] >= prGoneAfter {
				gone = append(gone, ref)
			}
		} else {
			delete(w.Runtime.GoneStreak, string(ref.Key()))
		}
		if ferr != nil {
			fetchErrs = append(fetchErrs, fmt.Sprintf("%s: %v", ref.Key(), ferr))
			// One PR we could not read makes the SCAN partial. The differ
			// will refuse to infer deletions; it must not conclude that a
			// PR vanished because a request timed out.
			next.Complete = false
			// Carry the previous state forward so the PR does not blink
			// out of the projection.
			if prev != nil {
				if old, ok := prev.PRs[ref.Key()]; ok {
					old.Complete = false
					next.PRs[ref.Key()] = old
				}
			}
			continue
		}
		if !st.Complete {
			next.Complete = false
		}
		next.PRs[st.Key] = st
	}
	if len(gone) > 0 {
		errs := map[model.PRKey]string{}
		for _, fe := range fetchErrs {
			if k, msg, ok := strings.Cut(fe, ": "); ok {
				errs[model.PRKey(k)] = msg
			}
		}
		retireGone(rep, w, gone, errs)
		if w.Runtime.Stopped {
			rep.Done = true
			return
		}
	}

	if len(fetchErrs) == len(w.PRs) {
		// Total failure: change nothing, do not diff, count the failure.
		w.Runtime.ConsecutiveFailures++
		w.Runtime.LastError = fmt.Sprintf("all %d PR fetches failed: %s", len(w.PRs), fetchErrs[0])
		rep.Error = w.Runtime.LastError
		if msg := frozenWake(w, name); msg != "" {
			rep.Wake = append(rep.Wake, msg)
		}
		return
	}

	if len(fetchErrs) > 0 {
		w.Runtime.LastError = fmt.Sprintf("%d/%d PR fetches failed: %s", len(fetchErrs), len(w.PRs), fetchErrs[0])
	} else {
		w.Runtime.LastError = ""
		w.Runtime.ConsecutiveFailures = 0
		w.Runtime.LastSuccess = next.TakenAt
	}

	delta := prdelta.Diff(rebaseline(prev, next), next, me)
	if w.Mode == model.ModeReviewer {
		prdelta.AsReviewer(delta, me)
	}
	if req.DryRun && len(delta.SuppressedDeletions) > 0 {
		rep.Logf("%s: deletions suppressed for %v (partial scan)", name, delta.SuppressedDeletions)
	}

	// The source's tiers are a suggestion; the core's trigger rules decide.
	now := time.Now()
	rep.Inbox = map[string]model.InboxItem{}
	rep.Events = plugin.Wire(delta.Events)
	for i, e := range delta.Events {
		for k, it := range model.InboxItems(next, []model.Event{e}, me, now) {
			rep.Inbox[k] = it
			rep.Events[i].Inbox = append(rep.Events[i].Inbox, k)
		}
	}
	if dropped := pruneClosed(w, next, time.Now()); len(dropped) > 0 {
		rep.Logf("%s: dropped %d closed/merged PR(s) past the archival grace: %s", name, len(dropped), strings.Join(dropped, ", "))
	}
	rep.Snapshot = next
	rep.Outbox, rep.Archive = true, true
}

// pruneClosed drops a closed or merged PR from the critic and its snapshot
// (so from the form's prs, threads included) once its last update is older
// than the archival grace, and keeps at most the model.RecentWindow most
// recently updated closed PRs within it. It runs after the round's diff, so
// the next round neither fetches nor diffs what it dropped; a form written
// before this existed is pruned on its first round. A critic whose PRs are
// ALL closed is left alone: that is the archival path's (MaybeArchive), and
// emptying it here would leave a critic with nothing to archive.
func pruneClosed(w *model.Critic, snap *model.Snapshot, now time.Time) []string {
	type closedPR struct {
		key     model.PRKey
		updated string
	}
	var closed []closedPR
	open := 0
	for _, ref := range w.PRs {
		st, ok := snap.PRs[ref.Key()]
		switch {
		case !ok:
			open++ // not read this round: no claim about it
		case st.Closed():
			closed = append(closed, closedPR{ref.Key(), st.UpdatedAt})
		default:
			open++
		}
	}
	if open == 0 || len(closed) == 0 {
		return nil
	}
	sort.Slice(closed, func(i, j int) bool { return closed[i].updated > closed[j].updated })
	grace := w.ArchiveGrace()
	drop := map[model.PRKey]bool{}
	for i, c := range closed {
		at, err := time.Parse(time.RFC3339, c.updated)
		// #108: an ended PR with no recorded time was read closed in an
		// earlier round (a form before #108 kept no updated_at): past the grace.
		if i >= model.RecentWindow || err != nil || now.Sub(at) > grace {
			drop[c.key] = true
		}
	}
	if len(drop) == 0 {
		return nil
	}
	keep := w.PRs[:0]
	var names []string
	for _, ref := range w.PRs {
		if drop[ref.Key()] {
			names = append(names, string(ref.Key()))
			delete(snap.PRs, ref.Key())
			delete(w.Runtime.GoneStreak, string(ref.Key()))
			continue
		}
		keep = append(keep, ref)
	}
	w.PRs = keep
	sort.Strings(names)
	return names
}

// fullReadBudget bounds the bytes of the PR states one round reads in full
// (#108): the whole reply is capped at plugin.MaxReply (8 MiB), and a round
// that read every PR in full (77 PRs, the edits unknown) went over it and
// failed. The round's events quote the same bodies (review N2), so the states
// get 3 MiB: states plus events stay under the cap with room to spare.
var fullReadBudget = 3 << 20
