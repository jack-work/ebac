package ghcache

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/jack-work/ebac/sdk/plugin"
)

// #71gg D4 (#107): a mark splits into FORM fields (what a deep read must follow at once) and CHECK fields (the
// checks digest and the rollup, which move every few minutes while CI runs). A CHECK-only move is read deep once CI
// settles, or at most every ChecksStuckEvery while it never does; never during the churn.
//
// #71gg D4b: mergeable and merge_state are neither. GitHub resets both to UNKNOWN on every open PR when the base
// branch moves and recomputes them lazily, so at a 5-min cadence they flip on nearly every PR between looks (12-03
// 22:21Z: 28 of 40 deep reads moved nothing else). They never cost a deep read: a move to a computed value is written
// into gh straight from the mark (mergeFromMark), and UNKNOWN ("not computed yet") is never news.

// formMoved says whether a FORM field differs: head, updatedAt, state, draft, or an issue's comment count.
func formMoved(a, b Mark) bool {
	return a.Head != b.Head || a.UpdatedAt != b.UpdatedAt || a.State != b.State || a.Draft != b.Draft ||
		a.Comments != b.Comments
}

// checksMoved says whether a CHECK field differs: the rollup or the checks digest.
func checksMoved(a, b Mark) bool {
	return a.Rollup != b.Rollup || a.Checks != b.Checks
}

// readMoved says whether a field a deep read follows moved (FORM or CHECK): mergeable and merge_state never count.
func readMoved(a, b Mark) bool {
	return formMoved(a, b) || checksMoved(a, b)
}

// knownMerge says GitHub has computed a mergeable or merge_state value: "" and UNKNOWN are not news.
func knownMerge(v string) bool {
	return v != "" && v != "UNKNOWN"
}

// checkTrigger says whether a CHECK move is due a deep read once CI settles: the rollup or the checks digest moved,
// or merge_state turned BLOCKED or UNSTABLE from another computed value (review B2: the digest counts by state, not
// by name, so a required check failing while an optional one passes moves only merge_state). UNKNOWN in between is
// never news: the storm's BLOCKED -> UNKNOWN -> BLOCKED does not trigger.
func checkTrigger(a, b Mark) bool {
	if checksMoved(a, b) {
		return true
	}
	into := b.MergeState == "BLOCKED" || b.MergeState == "UNSTABLE"
	return into && knownMerge(a.MergeState) && a.MergeState != b.MergeState
}

// pendingMark is a write built from the marks alone this round, and what it moves in the entity once it is sent.
type pendingMark struct {
	fw    plugin.FormWrite
	apply func()
}

// mergeFromMark follows a PR's mergeable and merge_state from this round's mark without a deep read (#71gg D4b):
// a computed value that differs from the last known one is written into the held, open PR's form (gh, guarded by
// Expect on the gh the core read: a seat's edit since is never overwritten, review B1), and apply moves the entity
// with it (the last known values, the agreed read-only hash so the write is not taken for a seat's edit, a digest
// mark so the next deep read writes again). UNKNOWN keeps the last known value and writes nothing. Nothing moves
// until a write is built (review N1: an unreadable form keeps the move pending, written once it is read).
// Last known values are refreshed at the tier cadence; UNKNOWN for hours keeps the last computed one (review N7).
func (s *syncer) mergeFromMark(p Pass, k string, e *Entity, m Mark) (*plugin.FormWrite, func()) {
	if e.Kind == KindIssue || e.DeepAt.IsZero() || m.State != "OPEN" {
		return nil, nil
	}
	mg, ms := e.Mark.Mergeable, e.Mark.MergeState
	if knownMerge(m.Mergeable) {
		mg = m.Mergeable
	}
	if knownMerge(m.MergeState) {
		ms = m.MergeState
	}
	if mg == e.Mark.Mergeable && ms == e.Mark.MergeState {
		return nil, nil
	}
	if _, held := s.children[k]; !held {
		return nil, nil // its next deep read writes the form whole
	}
	fv := readForm(p.Owned[k])
	if fv.gh == nil {
		return nil, nil
	}
	g := *fv.gh
	g.Mergeable, g.MergeState = mg, ms
	fw := plugin.FormWrite{Key: k, Set: map[string]json.RawMessage{"gh": mustJSON(g.wire())},
		Expect: map[string]json.RawMessage{"gh": fv.ghRaw}}
	return &fw, func() {
		e.Mark.Mergeable, e.Mark.MergeState = mg, ms
		if e.RO != "" {
			e.RO = roHash(&g)
		}
		if !strings.HasSuffix(e.Digest, "|merge-mark") {
			e.Digest += "|merge-mark" // the next deep read writes the form again, whatever it computes
		}
	}
}

// deepReasons is the round log's count of this round's deep reads by reason ("mark:<field>" for a mark move), so a
// measured hour is attributable from the journal alone (#71gg D4b).
func deepReasons(recs []DeepRec) string {
	n := map[string]int{}
	for _, d := range recs {
		why := d.Why
		if why == "mark" {
			why = "mark:" + strings.Join(d.Moved, "+")
		}
		n[why]++
	}
	keys := make([]string, 0, len(n))
	for k := range n {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + strconv.Itoa(n[k])
	}
	return strings.Join(parts, " ")
}

// checksSettled says whether a checks digest ("run:SUCCESS=4,status:PENDING=1") has no count in a pending state
// (StateOf's "pending": PENDING, QUEUED, IN_PROGRESS, WAITING, REQUESTED, EXPECTED). No checks is settled.
func checksSettled(digest string) bool {
	if digest == "" {
		return true
	}
	for _, part := range strings.Split(digest, ",") {
		_, rest, _ := strings.Cut(part, ":")
		state, _, _ := strings.Cut(rest, "=")
		if StateOf[state] == "pending" {
			return false
		}
	}
	return true
}
