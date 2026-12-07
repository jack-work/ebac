// Package goalbeat is a seat's goal beat (#137): it diffs the seat's goal
// PRs on the GitHub cache against what it last saw and pings the seat's role
// with the deltas only, at most once per model.GoalBeatCoalesce. It reads
// nothing but what the core hands it (the goal list, the listed PRs' cache
// gh keys) and holds no forge credential.
package goalbeat

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// Plugin serves goal-beat (in the ebac-gh binary). Now nil is time.Now.
type Plugin struct {
	Now func() time.Time
}

// maxPingText is the core's one-line ping bound (poll.ValidatePings).
const maxPingText = 400

// pingHead starts every ping.
const pingHead = "goal beat: "

// gh is the part of a cache entity's gh key a goal beat reads.
type gh struct {
	Kind           string `json:"kind"`
	Number         int    `json:"number"`
	State          string `json:"state"`
	Draft          bool   `json:"draft"`
	Head           string `json:"head"`
	Mergeable      string `json:"mergeable"`
	MergeState     string `json:"merge_state"`
	ReviewDecision string `json:"review_decision"`
	Reviews        map[string]struct {
		State string `json:"state"`
		Sha   string `json:"sha"`
	} `json:"reviews"`
}

func (pl Plugin) Handle(ctx context.Context, req plugin.Request) (*plugin.Reply, error) {
	if req.Op != plugin.OpRound {
		return nil, fmt.Errorf("op %q not supported: a goal beat has no brief, post or outbox", req.Op)
	}
	w := &req.Critic
	if w.Maintainer == "" {
		return nil, fmt.Errorf("%s: no maintainer (the seat's role it pings): set it in the trusted config", w.Name)
	}
	now := time.Now
	if pl.Now != nil {
		now = pl.Now
	}
	before := w.Runtime.GoalBeat
	st := &model.GoalBeatState{}
	if before != nil {
		// Work on a copy: a dry run returns the state it was given (B4).
		if err := json.Unmarshal(model.MustJSON(before), st); err != nil {
			return nil, fmt.Errorf("%s: goal beat state unreadable: %w", w.Name, err)
		}
	}
	st.InFlight = 0 // the core settles each ping before the next round (GoalBeatDelivered)
	w.Runtime.GoalBeat = st
	rep := &plugin.Reply{Critic: w, Done: true}
	// Every path below succeeds: the round clears a failure the core recorded
	// earlier (#137b, as orgapprove), so ebac ls reads the beat's health.
	w.Runtime.ConsecutiveFailures, w.Runtime.LastError = 0, ""
	w.Runtime.LastSuccess = now().UTC()
	defer func() {
		if req.DryRun {
			w.Runtime.GoalBeat = before
		}
	}()
	list, bad := model.GoalList(req.Inputs[model.GoalBeatListKey])
	for _, b := range bad {
		rep.Logf("%s: %s.%s: %s ignored", w.Name, model.GoalBeatListKey, model.GoalBeatListField, b)
	}
	st.Listed = list
	listed := map[int]bool{}
	for _, n := range list {
		listed[n] = true
	}
	seen := map[string]model.GoalFields{}
	missing := map[string]bool{}
	var deltas []model.GoalDelta
	for _, n := range list {
		k := strconv.Itoa(n)
		f, ok := fieldsOf(req.Owned[model.GHCachePRKey(w.GoalBeatRepo(), n)], n)
		if !ok {
			missing[k] = true
			if !st.Missing[k] {
				deltas = append(deltas, model.GoalDelta{PR: n, Text: fmt.Sprintf("#%d not on the GitHub cache: unwatched", n)})
			}
			if old, had := st.Seen[k]; had {
				seen[k] = old // keep what was seen; a return compares against it
			}
			continue
		}
		old, had := st.Seen[k]
		if had {
			f = keepKnown(old, f)
		}
		seen[k] = f
		if !had {
			continue // first sight (newly listed): the baseline, never a ping
		}
		deltas = append(deltas, diff(n, old, f)...)
	}
	st.Seen = seen // an unlisted PR is forgotten: listing it again is a new baseline
	st.Missing = missing
	var keep []model.GoalDelta
	for _, d := range st.Pending {
		if listed[d.PR] {
			keep = append(keep, d) // a PR taken off the list is never pinged for (F1)
		}
	}
	st.Pending = append(keep, deltas...)
	if len(missing) > 0 {
		rep.Logf("%s: %d of %d goal PR(s) not on the cache", w.Name, len(missing), len(list))
	}
	if len(st.Pending) == 0 {
		rep.Logf("%s: %d goal PR(s), no change", w.Name, len(list))
		return rep, nil
	}
	t := now().UTC()
	if !st.PingedAt.IsZero() && t.Before(st.PingedAt.Add(model.GoalBeatCoalesce)) {
		due := st.PingedAt.Add(model.GoalBeatCoalesce)
		rep.Rewake = map[string]string{"goal-beat": due.Format(time.RFC3339Nano)}
		rep.Logf("%s: %d change(s) held until %s (one ping per %s)", w.Name, len(st.Pending), due.Format(time.RFC3339), model.GoalBeatCoalesce)
		return rep, nil
	}
	text, carried := pingText(st.Pending)
	rep.Pings = []plugin.Ping{{To: w.Maintainer, Text: text}}
	st.InFlight, st.PingedAt = carried, t
	if carried < len(st.Pending) {
		// The rest go in the next ping, at the window's end.
		rep.Rewake = map[string]string{"goal-beat": t.Add(model.GoalBeatCoalesce).Format(time.RFC3339Nano)}
	}
	rep.Logf("%s: ping %s: %d of %d change(s)", w.Name, w.Maintainer, carried, len(st.Pending))
	return rep, nil
}

// fieldsOf reads a cache entity's gh into the goal fields; ok is false when
// the PR has no readable cache form.
func fieldsOf(owned map[string]json.RawMessage, n int) (model.GoalFields, bool) {
	raw, ok := owned["gh"]
	if !ok {
		return model.GoalFields{}, false
	}
	var g gh
	if err := json.Unmarshal(raw, &g); err != nil || g.Number != n || g.Head == "" {
		return model.GoalFields{}, false
	}
	var at []string
	for login, r := range g.Reviews {
		if r.Sha == g.Head {
			at = append(at, login+"="+r.State)
		}
	}
	sort.Strings(at)
	return model.GoalFields{Head: g.Head, State: g.State, Draft: g.Draft, Mergeable: g.Mergeable, MergeState: g.MergeState,
		ReviewDecision: g.ReviewDecision, ReviewsAtHead: strings.Join(at, ",")}, true
}

// unknown says GitHub has not computed a mergeability yet (after a push or
// a base move): not a value, so it neither pings nor replaces the last one
// seen (the #71gg D4b rule; B2).
func unknown(v string) bool { return v == "" || v == "UNKNOWN" }

// keepKnown is f with an unknown mergeable or merge state replaced by the
// last one seen.
func keepKnown(old, f model.GoalFields) model.GoalFields {
	if unknown(f.Mergeable) {
		f.Mergeable = old.Mergeable
	}
	if unknown(f.MergeState) {
		f.MergeState = old.MergeState
	}
	return f
}

// diff is one delta per changed field: "#N field old -> new". Heads compare
// in full (F2) and render short.
func diff(n int, a, b model.GoalFields) []model.GoalDelta {
	var out []model.GoalDelta
	add := func(field string, changed bool, x, y string) {
		if changed {
			out = append(out, model.GoalDelta{PR: n, Text: fmt.Sprintf("#%d %s %s -> %s", n, field, orNone(x), orNone(y))})
		}
	}
	add("head", a.Head != b.Head, short(a.Head, b.Head), short(b.Head, a.Head))
	add("state", a.State != b.State, a.State, b.State)
	add("draft", a.Draft != b.Draft, strconv.FormatBool(a.Draft), strconv.FormatBool(b.Draft))
	add("mergeable", a.Mergeable != b.Mergeable, a.Mergeable, b.Mergeable)
	add("merge_state", a.MergeState != b.MergeState, a.MergeState, b.MergeState)
	add("review_decision", a.ReviewDecision != b.ReviewDecision, a.ReviewDecision, b.ReviewDecision)
	add("reviews_at_head", a.ReviewsAtHead != b.ReviewsAtHead, a.ReviewsAtHead, b.ReviewsAtHead)
	return out
}

// short is sha cut to 7, or longer until it differs from other (two heads
// sharing a 7-character prefix still read as two heads).
func short(sha, other string) string {
	n := 7
	for n < len(sha) && n < len(other) && sha[:n] == other[:n] {
		n++
	}
	if len(sha) > n {
		return sha[:n]
	}
	return sha
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// pingText renders the oldest deltas into one line inside the core's bound:
// "goal beat: " and deltas joined by "; ", then "; +K more" when K do not
// fit (they stay pending). carried is how many it renders. A first delta too
// long on its own is cut, never dropped (F4).
func pingText(deltas []model.GoalDelta) (text string, carried int) {
	text = pingHead
	for i, d := range deltas {
		sep := ""
		if i > 0 {
			sep = "; "
		}
		room := maxPingText
		if i < len(deltas)-1 {
			room -= len(fmt.Sprintf("; +%d more", len(deltas)-i))
		}
		if len(text)+len(sep)+len(d.Text) > room {
			if i == 0 {
				cut := room - len(text) - len("...")
				return text + d.Text[:cut] + "..." + more(len(deltas)-1), 1
			}
			return text + more(len(deltas)-i), i
		}
		text += sep + d.Text
	}
	return text, len(deltas)
}

func more(k int) string {
	if k == 0 {
		return ""
	}
	return fmt.Sprintf("; +%d more", k)
}
