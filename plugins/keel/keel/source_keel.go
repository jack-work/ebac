package keel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/figaro/api/handle"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// Source translates one keel repo's comment threads into a critic's inbox. It
// reads through the read endpoint; the outbox (post.<id>: replies, new threads on
// a file line, resolves) goes through the write endpoint (post.go).
//
// It is the ebac-keel plugin.
type Plugin struct {
	// Client, when set, is used as is (tests); otherwise it is built from the
	// critic's keel ref.
	Client *Client
	// Writer, when set, replaces the write endpoint (tests).
	Writer Writer
}

func (pl Plugin) Handle(ctx context.Context, req plugin.Request) (*plugin.Reply, error) {
	w := &req.Critic
	switch req.Op {
	case plugin.OpRound:
		if w.Keel == nil || w.Keel.Repo == "" {
			return nil, fmt.Errorf("%s: keel critic without a repo", w.Name)
		}
		cl := pl.Client
		if cl == nil {
			cl = ForRef(w.Keel)
		}
		rep := round(ctx, cl, w, req.Seat, req.Keys)
		rep.Outbox = w.Write
		return rep, nil
	case plugin.OpPost:
		if w.Keel == nil || w.Keel.Repo == "" {
			return nil, fmt.Errorf("%s: keel critic without a repo", w.Name)
		}
		cl := pl.Client
		if cl == nil {
			cl = ForRef(w.Keel)
		}
		wr := pl.Writer
		if wr == nil {
			wr = WriteEndpoint{Socket: WriteSocket()}
		}
		sendPosts(ctx, cl, wr, w, req.Posts)
		return &plugin.Reply{Posts: req.Posts}, nil
	case plugin.OpRefHead:
		if w.Keel == nil || w.Keel.Repo == "" || req.Doc == "" || req.Ref == "" {
			return nil, fmt.Errorf("%s: refhead needs a keel critic, a ref and a doc", w.Name)
		}
		cl := pl.Client
		if cl == nil {
			cl = ForRef(w.Keel)
		}
		head, _, err := RefHead(ctx, cl, w.Keel.Repo, req.Ref, req.Doc)
		if err != nil {
			return nil, err
		}
		return &plugin.Reply{Rev: head}, nil
	case plugin.OpBrief:
		return &plugin.Reply{Brief: keelBrief(w, plugin.Unwire(req.Pending))}, nil
	}
	return nil, fmt.Errorf("op %q not supported", req.Op)
}

const (
	EvKeelNew      model.EventKind = "keel_new"
	EvKeelEdited   model.EventKind = "keel_edited"
	EvKeelResolved model.EventKind = "keel_resolved"
	EvKeelReopened model.EventKind = "keel_reopened"

	keelQuoteBytes = 300
	keelGoneAfter  = 3 // consecutive "gone" answers before the repo is declared gone
)

var feedWait = keelcfg.FeedWait

// keelBlindAfter is how long the watcher may fail before it tells the seat it
// is not hearing keel. A var so a test can shorten it.
var keelBlindAfter = 10 * time.Minute

// IndexEntry is one thread on the form's lean index (key threads): no bodies.
type IndexEntry struct {
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Resolved bool   `json:"resolved,omitempty"`
	N        int    `json:"n"`
	LastBy   string `json:"last_by,omitempty"`
}

func nametagAccount(n string) string {
	if _, account, ok := strings.Cut(n, " ⟩ "); ok {
		return account
	}
	return n
}

func exactly(e FeedEvent, nametags []string) bool {
	for _, want := range nametags {
		want = strings.TrimSpace(want)
		if want != "" && e.Author != "" && e.Signed == want && e.Author == nametagAccount(want) {
			return true
		}
	}
	return false
}

func nametagAccounts(ref *model.KeelRef) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range append(append([]string{}, ref.Self...), ref.WaitingOn...) {
		if a := nametagAccount(strings.TrimSpace(n)); a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

func seatNametags(seat string, accounts []string) []string {
	seat = strings.TrimPrefix(strings.TrimSpace(seat), "@")
	if seat == "" {
		return nil
	}
	names := []string{"Figaro", "Figaro " + seat}
	if len(seat) > 8 {
		names = append(names, "Figaro "+seat[:8])
	}
	if h := handle.Words(seat, handle.MinWords); h != "" {
		names = append(names, "Figaro "+h)
	}
	var out []string
	for _, a := range accounts {
		for _, n := range names {
			out = append(out, n+" ⟩ "+a)
		}
	}
	return out
}

func withSeat(ref *model.KeelRef, seat string) *model.KeelRef {
	r := *ref
	r.Self = append(append([]string{}, ref.Self...), seatNametags(seat, nametagAccounts(ref))...)
	return &r
}

// keelDiff compares a fetch with what was seen. The first round only records.
// The seat's own comments are never announced. Seen is rebuilt from the fetch,
// so it never outgrows it.
func keelDiff(st *model.KeelState, ref *model.KeelRef, byPath map[string][]Thread) (events []model.Event, items map[string]model.InboxItem, index map[string]IndexEntry) {
	items, index = map[string]model.InboxItem{}, map[string]IndexEntry{}
	first := st.Seen == nil
	seen, resolved := map[string]string{}, map[string]bool{}
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	repo := model.PRKey(ref.Repo)
	for _, p := range paths {
		if !model.KeelPathMatches(p, ref.Paths) {
			continue
		}
		for _, t := range byPath[p] {
			if t.ID == "" {
				continue
			}
			ix := indexEntry(p, t)
			line := ix.Line
			index[t.ID] = ix
			resolved[t.ID] = t.Resolved
			if was, known := st.Resolved[t.ID]; !first && known && was != t.Resolved {
				kind := EvKeelReopened
				if t.Resolved {
					kind = EvKeelResolved
				}
				events = append(events, model.Event{Kind: kind, Tier: model.TierRecord, PR: repo, ThreadID: t.ID, Path: p})
			}
			for _, c := range t.Comments {
				if c.ID == "" {
					continue
				}
				d := model.BodyDigest(c.Body)
				prev, had := st.Seen[c.ID]
				seen[c.ID] = d
				who := FeedEvent{Signed: c.Author, Author: c.Account}
				if first || prev == d || exactly(who, ref.Self) {
					continue
				}
				kind := EvKeelNew
				if had {
					kind = EvKeelEdited
				}
				tier := model.TierRecord
				if !t.Resolved || !had {
					tier = model.TierWake
				}
				body, cut := model.CutBody(c.Body, model.InboxItemBytes)
				quote, _ := model.CutBody(t.Quote, keelQuoteBytes)
				events = append(events, model.Event{Kind: kind, Tier: tier, PR: repo, ThreadID: t.ID, Comment: c.ID, Author: c.Author,
					Path: p, Detail: model.FirstLine(body), Text: c.Body})
				items["keel-"+c.ID] = model.InboxItem{Kind: string(kind), By: c.Author, Time: c.Created.UTC().Format(time.RFC3339),
					Thread: t.ID, Path: p, Line: line, Quote: quote, Body: body, Cut: cut,
					Fetch: fmt.Sprintf("keel %s, thread %s: GET %s | jq '.paths[%q][] | select(.id==%q)'", ref.Repo, t.ID, ThreadsPath(ref.Repo), p, t.ID)}
			}
		}
	}
	st.Seen, st.Resolved = seen, resolved
	return events, items, index
}

func indexEntry(p string, t Thread) IndexEntry {
	ix := IndexEntry{Path: p, Resolved: t.Resolved, N: len(t.Comments)}
	if t.Anchor != nil {
		ix.Line = t.Anchor.StartLine
	}
	if n := len(t.Comments); n > 0 {
		ix.LastBy = t.Comments[n-1].Author
	}
	return ix
}

func buildIndex(ref *model.KeelRef, byPath map[string][]Thread) map[string]IndexEntry {
	index := map[string]IndexEntry{}
	for p, ts := range byPath {
		if !model.KeelPathMatches(p, ref.Paths) {
			continue
		}
		for _, t := range ts {
			if t.ID != "" {
				index[t.ID] = indexEntry(p, t)
			}
		}
	}
	return index
}

type keelRound struct {
	events []model.Event
	items  map[string]model.InboxItem
	index  map[string]IndexEntry
	// pos is each item's comment's place in its thread (0: the head), for
	// the inbox scope.
	pos   map[string]int
	quiet bool
}

// positions maps every comment's inbox key to its place in its thread.
func positions(byPath map[string][]Thread) map[string]int {
	pos := map[string]int{}
	for _, ts := range byPath {
		for _, t := range ts {
			for i, c := range t.Comments {
				pos["keel-"+c.ID] = i
			}
		}
	}
	return pos
}

func fetchRound(ctx context.Context, cl *Client, st *model.KeelState, ref *model.KeelRef) (keelRound, error) {
	if !ref.Feed {
		byPath, err := cl.Threads(ctx, ref.Repo)
		if err != nil {
			return keelRound{}, err
		}
		ev, items, index := keelDiff(st, ref, byPath)
		return keelRound{events: ev, items: items, index: index, pos: positions(byPath)}, nil
	}
	if !st.FeedStarted {
		head, err := feedHead(ctx, cl, ref.Repo)
		if err != nil {
			return keelRound{}, err
		}
		byPath, err := cl.Threads(ctx, ref.Repo)
		if err != nil {
			return keelRound{}, err
		}
		ev, items, index := keelDiff(st, ref, byPath)
		st.Cursor, st.FeedStarted = head, true
		st.Seen, st.Resolved = nil, nil
		return keelRound{events: ev, items: items, index: index, pos: positions(byPath)}, nil
	}
	evs, next, err := cl.Events(ctx, ref.Repo, st.Cursor, feedWait)
	if err != nil {
		return keelRound{}, err
	}
	if len(evs) == 0 {
		st.Cursor = next
		return keelRound{quiet: feedWait > 0}, nil
	}
	byPath, err := cl.Threads(ctx, ref.Repo)
	if err != nil {
		return keelRound{}, err
	}
	r := feedDiff(st.Cursor, ref, evs, byPath)
	r.pos = positions(byPath)
	st.Cursor = next
	return r, nil
}

func feedHead(ctx context.Context, cl *Client, repo string) (int64, error) {
	var after int64
	for {
		evs, next, err := cl.Events(ctx, repo, after, 0)
		if err != nil {
			return 0, err
		}
		if len(evs) == 0 {
			return next, nil
		}
		after = next
	}
}

func feedDiff(after int64, ref *model.KeelRef, evs []FeedEvent, byPath map[string][]Thread) keelRound {
	type found struct {
		path string
		t    Thread
		c    Comment
	}
	byComment := map[string]found{}
	for p, ts := range byPath {
		for _, t := range ts {
			for _, c := range t.Comments {
				byComment[c.ID] = found{p, t, c}
			}
		}
	}
	r := keelRound{items: map[string]model.InboxItem{}, index: buildIndex(ref, byPath)}
	repo := model.PRKey(ref.Repo)
	done := map[string]bool{}
	for _, e := range evs {
		if e.Seq <= after || !model.KeelPathMatches(e.Path, ref.Paths) {
			continue
		}
		switch e.Kind {
		case "thread.resolved", "thread.reopened":
			kind := EvKeelReopened
			if e.Kind == "thread.resolved" {
				kind = EvKeelResolved
			}
			r.events = append(r.events, model.Event{Kind: kind, Tier: model.TierRecord, PR: repo, ThreadID: e.Thread, Path: e.Path})
		case "comment.created", "comment.edited":
			x, ok := byComment[e.Comment]
			if !ok || done[e.Comment] || exactly(e, ref.Self) {
				continue
			}
			done[e.Comment] = true
			kind := EvKeelNew
			if e.Kind == "comment.edited" {
				kind = EvKeelEdited
			}
			tier := model.TierRecord
			if !x.t.Resolved || e.Kind == "comment.created" {
				tier = model.TierWake
			}
			line := indexEntry(x.path, x.t).Line
			body, cut := model.CutBody(x.c.Body, model.InboxItemBytes)
			quote, _ := model.CutBody(x.t.Quote, keelQuoteBytes)
			r.events = append(r.events, model.Event{Kind: kind, Tier: tier, PR: repo, ThreadID: x.t.ID, Comment: x.c.ID, Author: e.Signed,
				Path: x.path, Detail: model.FirstLine(body), Text: x.c.Body})
			r.items["keel-"+x.c.ID] = model.InboxItem{Kind: string(kind), By: e.Signed, Time: x.c.Created.UTC().Format(time.RFC3339),
				Thread: x.t.ID, Path: x.path, Line: line, Quote: quote, Body: body, Cut: cut,
				Fetch: fmt.Sprintf("keel %s, thread %s: GET %s | jq '.paths[%q][] | select(.id==%q)'", ref.Repo, x.t.ID, ThreadsPath(ref.Repo), x.path, x.t.ID)}
		}
	}
	return r
}

func round(ctx context.Context, cl *Client, w *model.Critic, seat string, keys map[string]json.RawMessage) *plugin.Reply {
	rep := &plugin.Reply{Critic: w}
	if w.Runtime.Keel == nil {
		w.Runtime.Keel = &model.KeelState{}
	}
	st := w.Runtime.Keel

	r, err := fetchRound(ctx, cl, st, withSeat(w.Keel, seat))
	if err != nil {
		if errors.Is(err, ErrGone) {
			st.GoneStreak++
			if st.GoneSince == "" {
				st.GoneSince = time.Now().UTC().Format(time.RFC3339)
			}
		} else {
			st.GoneStreak = 0
		}
		w.Runtime.ConsecutiveFailures++
		w.Runtime.LastError = err.Error()
		if st.FailSince == "" {
			st.FailSince = time.Now().UTC().Format(time.RFC3339)
		}
		if st.GoneStreak >= keelGoneAfter {
			keelGone(rep, w, err)
			return rep
		}
		keelBlind(rep, w, err)
		rep.Error = err.Error()
		return rep
	}
	st.GoneStreak, st.GoneSince = 0, ""
	if st.Blind {
		rep.Unset = append(rep.Unset, "blind")
		rep.Logf("%s: hearing keel again (blind since %s)", w.Name, st.FailSince)
	}
	st.FailSince, st.Blind, st.BlindErr = "", false, ""
	w.Runtime.ConsecutiveFailures = 0
	w.Runtime.LastError = ""
	w.Runtime.LastSuccess = time.Now().UTC()

	if r.index != nil {
		st.Open = openIDs(r.index)
	}
	sc, serr := resolveScope(st, keys)
	if serr != st.ScopeErr {
		if serr == "" {
			rep.Unset = append(rep.Unset, model.KeelScopeErr)
		} else {
			rep.SetKey(model.KeelScopeErr, serr)
			rep.Logf("%s: %s", w.Name, serr)
		}
		st.ScopeErr = serr
	}
	sc.apply(&r)

	now := time.Now().UTC().Format(time.RFC3339)
	for k, it := range r.items {
		it.At = now
		r.items[k] = it
	}
	rep.Inbox = r.items
	rep.Events = plugin.Wire(r.events)
	for i, e := range r.events {
		if _, ok := r.items["keel-"+e.Comment]; ok {
			rep.Events[i].Inbox = []string{"keel-" + e.Comment}
		}
	}
	switch {
	case !sc.mirrors("threads"):
		rep.Unset = append(rep.Unset, "threads")
	case r.index != nil:
		rep.SetKey("threads", sc.indexValue(r.index))
	}
	reviewRound(ctx, cl, rep, w, st, keys)
	rep.Quiet = r.quiet && len(rep.Events) == 0 && len(rep.Inbox) == 0 && len(rep.Wake) == 0 &&
		len(rep.Set) == 0 && len(rep.Forms) == 0 && len(rep.Pings) == 0
	return rep
}

var RefHead = func(ctx context.Context, cl *Client, repo, ref, doc string) (string, []Thread, error) {
	if err := model.KeelReviewRefOK(ref); err != nil {
		return "", nil, err
	}
	path := ThreadsPath(repo) + "?" + url.Values{"rev": {ref}, "path": {doc}, "place": {"0"}}.Encode()
	body, err := cl.get(ctx, path, 0)
	if err != nil {
		return "", nil, err
	}
	var out struct {
		Rev   string               `json:"rev"`
		Paths *map[string][]Thread `json:"paths"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Paths == nil {
		return "", nil, fmt.Errorf("keel GET threads at %s: want rev and paths (%v): %s", ref, err, snippet(body))
	}
	if !model.KeelHeadOK(out.Rev) {
		return "", nil, fmt.Errorf("keel GET threads at %s: rev %q is not a commit sha", ref, snippet([]byte(out.Rev)))
	}
	return out.Rev, (*out.Paths)[doc], nil
}

// reviewRound computes review_state from this round's facts only: the
// ref's head and the doc's threads read now at the ref (a failed read:
// waiting, rev_checked false), and the core's verification of the review key
// and the verdicts (review_check). Nothing is carried from earlier rounds,
// and the value is rewritten whenever the form's differs (a hand-written
// review_state does not survive a round).
func reviewRound(ctx context.Context, cl *Client, rep *plugin.Reply, w *model.Critic, st *model.KeelState,
	keys map[string]json.RawMessage) {
	cfg, verdicts, ok, err := readReview(keys)
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	if errText != st.ReviewErr {
		if errText == "" {
			rep.Unset = append(rep.Unset, "review_error")
		} else {
			rep.SetKey("review_error", errText)
		}
		st.ReviewErr = errText
	}
	onForm := keys[keelcfg.ReviewStateKey]
	var chk model.KeelReviewCheck
	_ = json.Unmarshal(keys[CheckKey], &chk) // absent: nothing valid (fails closed)
	if !ok {
		st.Review = nil
		if w.Keel.ReviewOf != "" {
			st.Review = &model.KeelReviewFacts{Critic: w.Keel.ReviewOf, State: "unknown", Why: "no review read from it this round"}
			if chk.Link != "" {
				st.Review.Why, st.Review.Link = "not followed: "+model.FirstLine(chk.Link), model.FirstLine(chk.Link)
			}
		}
		if len(onForm) > 0 && string(onForm) != "null" {
			rep.Unset = append(rep.Unset, keelcfg.ReviewStateKey)
		}
		return
	}
	open := map[string]IndexEntry{}
	rev, threads, rerr := RefHead(ctx, cl, w.Keel.Repo, cfg.Ref, cfg.Doc)
	if rerr != nil {
		rep.Logf("%s: review head of %s: %v", w.Name, cfg.Ref, rerr)
		rev = "" // unknown: never pass
	}
	threadsKnown := rerr == nil
	for _, t := range threads {
		if !t.Resolved {
			open[t.ID] = IndexEntry{Path: cfg.Doc}
		}
	}
	rs := reviewState(cfg, chk.Config, verdicts, open, rev, func(role string, v Verdict) bool {
		return chk.Roles[role].Valid
	})
	of := w.Name
	if w.Keel.ReviewOf != "" {
		of = w.Keel.ReviewOf
	}
	reviewers := append([]string(nil), cfg.Reviewers...)
	sort.Strings(reviewers)
	holds := append([]string(nil), chk.SeatHolds...)
	sort.Strings(holds)
	st.Review = &model.KeelReviewFacts{Critic: of, Doc: cfg.Doc, Ref: cfg.Ref, Rev: rev, State: rs.State, Why: rs.why(threadsKnown),
		Open: openIDs(open), Reviewers: reviewers, SeatHolds: holds}
	b := model.MustJSON(rs)
	if !jsonEqual(b, onForm) {
		rep.SetKey(keelcfg.ReviewStateKey, rs)
	}
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func keelBrief(w *model.Critic, events []model.Event) string {
	var b strings.Builder
	b.WriteString(deliveryLine(w) + "\n")
	wake := 0
	for _, e := range events {
		if e.Tier != model.TierWake {
			continue
		}
		wake++
		what := "NEW"
		if e.Kind == EvKeelEdited {
			what = "EDITED"
		}
		fmt.Fprintf(&b, "- %s by %s on %s, thread %s: %s\n", what, e.Author, e.Path, e.ThreadID, e.Detail)
	}
	if n := len(events) - wake; n > 0 {
		fmt.Fprintf(&b, "(%d background change(s): resolves, reopens, edits in resolved threads.)\n", n)
	}
	if a := expectedAction(w); a != "" {
		b.WriteString(a + "\n")
	}
	if sc := briefScope(w); sc.partial() {
		fmt.Fprintf(&b, "Comments are in form %s, key inbox (cut at %d B). %s "+
			"When finished: ebac ack --critic %s --round %d\n", w.FormID, model.InboxItemBytes, sc.describe(w.Keel.Repo), w.Name, w.Runtime.Round)
		return b.String()
	}
	fmt.Fprintf(&b, "Comments are in form %s, key inbox (cut at %d B); key threads indexes every thread. "+
		"When finished: ebac ack --critic %s --round %d\n", w.FormID, model.InboxItemBytes, w.Name, w.Runtime.Round)
	return b.String()
}

func deliveryLine(w *model.Critic) string {
	st := w.Runtime.Keel
	if st == nil {
		st = &model.KeelState{}
	}
	head := fmt.Sprintf("ebac %s round %d: keel %s", w.Name, w.Runtime.Round, w.Keel.Repo)
	if len(w.Keel.WaitingOn) > 0 {
		head += ", waiting on " + strings.Join(oneLine(w.Keel.WaitingOn), " or ")
	}
	rv := st.Review
	if rv == nil {
		paths := "every path"
		if len(w.Keel.Paths) > 0 {
			paths = "paths " + strings.Join(w.Keel.Paths, ",")
		}
		return fmt.Sprintf("%s, %s, %s on them, no review on this critic.", head, paths, openThreads(st.Open))
	}
	if rv.Doc == "" {
		return fmt.Sprintf("%s, %s on the watched paths, review %s: review_state %s (%s).", head, openThreads(st.Open), rv.Critic, rv.State, rv.Why)
	}
	rev := "head " + rv.Rev
	if rv.Rev == "" {
		rev = "head unknown (not read this round)"
	}
	open := openThreads(rv.Open) + " on the doc"
	if len(st.Open) != len(rv.Open) {
		open += fmt.Sprintf(", %d on the watched paths", len(st.Open))
	}
	state := "review_state " + rv.State
	if rv.Why != "" {
		state += " (" + rv.Why + ")"
	}
	of := ""
	if rv.Critic != w.Name {
		of = " of review " + rv.Critic
	}
	return fmt.Sprintf("%s, doc %s on %s at %s, %s, %s%s.", head, model.FirstLine(rv.Doc), model.FirstLine(rv.Ref), rev, open, state, of)
}

func openThreads(ids []string) string {
	s := fmt.Sprintf("%d open thread", len(ids))
	if len(ids) != 1 {
		s += "s"
	}
	if len(ids) > 0 && len(ids) <= 5 {
		s += " (" + strings.Join(ids, ", ") + ")"
	}
	return s
}

func expectedAction(w *model.Critic) string {
	st := w.Runtime.Keel
	if st == nil || st.Review == nil {
		return ""
	}
	rv := st.Review
	if w.Keel.ReviewOf == "" {
		return fmt.Sprintf("You are the author side: answer every open thread with kc reply %s <base>..<head> <thread> "+
			"\"FIXED <sha>|WILLFIX <ref>|PUSHBACK <reason>|ACCEPT\" --as \"%s\"; never record a verdict on your own change.",
			w.Keel.Repo, selfAlias(w.Keel))
	}
	if rv.Link != "" {
		return fmt.Sprintf("You were to review %s, but this critic does not follow it: %s. No verdict can be recorded from this seat: "+
			"re-lease a reviewer seat for it, or answer the author by message.", rv.Critic, rv.Link)
	}
	if rv.Doc != "" && len(rv.SeatHolds) == 0 {
		return fmt.Sprintf("You review %s, but your seat holds none of its reviewer roles (%s), so ebac verdict would refuse you: "+
			"re-lease a reviewer seat for it, or answer the author by message.", rv.Critic, strings.Join(oneLine(rv.Reviewers), ", "))
	}
	role := "<your role>"
	if rs := oneLine(rv.SeatHolds); len(rs) == 1 {
		role = rs[0]
	} else if len(rs) > 1 {
		role = "<your role: " + strings.Join(rs, "|") + ">"
	}
	verdict := fmt.Sprintf("when settled: ebac verdict --critic %s --role %s --verdict pass|changes|comment --rev %s", rv.Critic, role, rv.Rev)
	switch {
	case rv.Doc == "":
		verdict = "no review was read from " + rv.Critic + " this round, so no verdict can be recorded yet."
	case rv.Rev == "":
		verdict = "a verdict needs the head of " + model.FirstLine(rv.Ref) + ", which keel did not give this round; ebac verdict refuses until it does."
	}
	return fmt.Sprintf("You review %s as %s: on FIXED verify at its sha and kc resolve the thread; on PUSHBACK withdraw or hold with evidence; %s",
		rv.Critic, role, verdict)
}

func selfAlias(ref *model.KeelRef) string {
	if len(ref.Self) == 1 {
		if alias, _, ok := strings.Cut(model.FirstLine(ref.Self[0]), " ⟩ "); ok && alias != "" {
			return alias
		}
	}
	return "<your alias>"
}

func openIDs(index map[string]IndexEntry) []string {
	var ids []string
	for id, ix := range index {
		if !ix.Resolved {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// briefScope is the scope the round ran under: the last good one.
func briefScope(w *model.Critic) scope {
	if st := w.Runtime.Keel; st != nil && st.Scope != nil {
		if sc, err := compileScope(*st.Scope); err == nil {
			return sc
		}
	}
	return scope{}
}

// keelBlind writes the form's key blind once failures outlast keelBlindAfter,
// wakes the seat the first time, and is cleared by the first good round.
func keelBlind(rep *plugin.Reply, w *model.Critic, cause error) {
	st := w.Runtime.Keel
	since, err := time.Parse(time.RFC3339, st.FailSince)
	if err != nil || time.Since(since) < keelBlindAfter {
		return
	}
	if st.Blind && st.BlindErr == cause.Error() {
		return
	}
	rep.SetKey("blind", map[string]string{"since": st.FailSince, "last_error": cause.Error(), "updated": time.Now().UTC().Format(time.RFC3339),
		"meaning": "ebac cannot read keel threads of " + w.Keel.Repo + ": comments since then are unseen until this key disappears"})
	if !st.Blind {
		rep.Wake = append(rep.Wake, fmt.Sprintf("ebac %s: BLIND since %s: cannot read keel %s (%v). Comments are unseen until form %s's key blind disappears; it clears itself on recovery.",
			w.Name, st.FailSince, w.Keel.Repo, cause, w.FormID))
		rep.Logf("%s: blind since %s: %v", w.Name, st.FailSince, cause)
	}
	st.Blind, st.BlindErr = true, cause.Error()
}

// keelGone marks the repo gone on the form, wakes the seat once and stops.
func keelGone(rep *plugin.Reply, w *model.Critic, cause error) {
	st := w.Runtime.Keel
	w.Runtime.Stopped = true
	w.Runtime.StopReason = fmt.Sprintf("keel threads gone since %s after %d consecutive answers: %v", st.GoneSince, st.GoneStreak, cause)
	action := "polling stopped. If the repo is not on ebac's keel allowlist (ebacThreadRepos) or the endpoint is down, fix that, then " +
		"ebac resume --critic " + w.Name + "; otherwise remove it: ebac rm --critic " + w.Name
	rep.Gone = append(rep.Gone, plugin.Gone{Key: "keel", Resource: "keel threads of " + w.Keel.Repo, Since: st.GoneSince, Error: cause.Error(), Action: action})
	rep.Wake = append(rep.Wake, fmt.Sprintf("ebac %s: keel threads of %s are gone (%v). Polling stopped; form %s's key gone says what to do.", w.Name, w.Keel.Repo, cause, w.FormID))
	rep.Done = true
	rep.Logf("%s: %s", w.Name, w.Runtime.StopReason)
}
