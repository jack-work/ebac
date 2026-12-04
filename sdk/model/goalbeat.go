package model

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SourceGoalBeat is a seat's goal beat (#137): it
// wakes the seat ONLY when one of its goal PRs moves on the GitHub cache
// (head, state, draft, mergeable, merge state, review decision, reviews at
// head), instead of a fixed 15-min beat that mostly finds nothing. It is
// cache-driven and holds no forge credential: the core hands it the
// seat's goal list (the beat.goal_prs key of its inputs form, the seat's own
// role form, read only) and the gh key of each listed PR's cache form. It
// pings only its trusted Maintainer (the seat's role), at most once per
// GoalBeatCoalesce; its every_sec is the backstop round.
const SourceGoalBeat = "goal-beat"

// GoalBeatListKey is the inputs-form key (an object) holding the goal list,
// GoalBeatListField its member: PR numbers, space- or comma-separated.
const (
	GoalBeatListKey   = "beat"
	GoalBeatListField = "goal_prs"
)

// GoalBeatListWake is the wake key ebacd gives a goal beat when its seat
// edits the goal list (the beat key of its inputs form): the round reads the
// new list at once, so a newly listed PR is baselined at the edit, not at the
// next backstop (B3).
const GoalBeatListWake = "goal-beat-list"

// GoalBeatCoalesce is the least time between two pings of one goal beat: a
// flap inside it is one ping, sent when it ends.
const GoalBeatCoalesce = 5 * time.Minute

// GoalBeatMaxList bounds a goal list: a seat watches a few PRs, not a repo.
const GoalBeatMaxList = 50

// GoalBeatState is what a goal beat keeps between rounds.
type GoalBeatState struct {
	// Seen are the fields last seen per listed PR, by number (decimal).
	Seen map[string]GoalFields `json:"seen,omitempty"`
	// Listed is the goal list the last round read: what the cache waker
	// wakes the critic for between rounds.
	Listed []int `json:"listed,omitempty"`
	// Missing are the listed PRs the cache did not hold, by number (decimal):
	// each is told to the seat once, when it goes missing.
	Missing map[string]bool `json:"missing,omitempty"`
	// Pending are the deltas not yet delivered, oldest first (held by the
	// coalesce window, or by a ping that did not reach the seat).
	Pending []GoalDelta `json:"pending,omitempty"`
	// InFlight is how many of Pending (from the front) the last ping
	// carried: the core drops them once the ping is delivered, and keeps
	// them (InFlight 0, PingedAt zero) when it is not.
	InFlight int `json:"in_flight,omitempty"`
	// PingedAt is when the critic last pinged its seat.
	PingedAt time.Time `json:"pinged_at,omitempty"`
}

// GoalDelta is one change of one goal PR, as the ping says it.
type GoalDelta struct {
	PR   int    `json:"pr"`
	Text string `json:"text"`
}

// GoalBeatDelivered settles the last ping (the core, after sending it):
// delivered drops the deltas it carried; not delivered keeps every delta and
// clears PingedAt, so the next round pings again at once.
func (s *GoalBeatState) GoalBeatDelivered(delivered bool) {
	if s == nil || s.InFlight == 0 {
		return
	}
	if delivered {
		n := min(s.InFlight, len(s.Pending))
		s.Pending = append([]GoalDelta(nil), s.Pending[n:]...)
	} else {
		s.PingedAt = time.Time{}
	}
	s.InFlight = 0
}

// GoalFields are the fields of a goal PR whose change wakes the seat.
type GoalFields struct {
	Head           string `json:"head,omitempty"`
	State          string `json:"state,omitempty"`
	Draft          bool   `json:"draft,omitempty"`
	Mergeable      string `json:"mergeable,omitempty"`
	MergeState     string `json:"merge_state,omitempty"`
	ReviewDecision string `json:"review_decision,omitempty"`
	// ReviewsAtHead are the reviews on the current head, "login=STATE"
	// sorted and comma-joined.
	ReviewsAtHead string `json:"reviews_at_head,omitempty"`
}

// GoalBeatTakes says whether a goal beat is woken for a moved cache entity:
// a PR of its repo on the goal list it last read.
func (w *Critic) GoalBeatTakes(owner, repo string, number int) bool {
	if w.SourceName() != SourceGoalBeat || w.Runtime.GoalBeat == nil {
		return false
	}
	if !strings.EqualFold(w.GoalBeatRepo(), owner+"/"+repo) {
		return false
	}
	for _, n := range w.Runtime.GoalBeat.Listed {
		if n == number {
			return true
		}
	}
	return false
}

// GoalBeatRepo is the repo a goal list's numbers name (discover_repo; set
// at creation): "" names none, and the round fails.
func (w *Critic) GoalBeatRepo() string { return w.DiscoverRepo }

// GHCacheRepoSlug is a repo's part of a GitHub-cache child key: its name,
// lower case, every byte outside [a-z0-9-] a dash (acme/My.Repo -> my-repo).
func GHCacheRepoSlug(repo string) string {
	_, name, _ := strings.Cut(repo, "/")
	b := []byte(strings.ToLower(name))
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			b[i] = '-'
		}
	}
	return string(b)
}

// GHCachePRKey is a tracked PR's child key on the GitHub cache:
// <slug>-pr-<n> (acme/widget#5 -> widget-pr-5). The cache names its forms by
// it; a goal beat finds them by it.
func GHCachePRKey(repo string, n int) string {
	return fmt.Sprintf("%s-pr-%d", GHCacheRepoSlug(repo), n)
}

// GoalList parses the inputs key beat ({"goal_prs": "1 2 3"}; a JSON array
// of numbers is taken too): unique positive numbers in order, at most
// GoalBeatMaxList; each unreadable token is returned in bad.
func GoalList(raw json.RawMessage) (list []int, bad []string) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, []string{"not an object"}
	}
	v, ok := obj[GoalBeatListField]
	if !ok {
		return nil, nil
	}
	var toks []string
	var s string
	var nums []json.Number
	switch {
	case json.Unmarshal(v, &s) == nil:
		toks = strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' })
	case json.Unmarshal(v, &nums) == nil:
		for _, n := range nums {
			toks = append(toks, n.String())
		}
	default:
		return nil, []string{"not a string or a list of numbers"}
	}
	have := map[int]bool{}
	for _, tok := range toks {
		n, err := strconv.Atoi(strings.TrimPrefix(tok, "#"))
		if err != nil || n <= 0 {
			bad = append(bad, fmt.Sprintf("%q is not a PR number", tok))
			continue
		}
		if have[n] {
			continue
		}
		if len(list) == GoalBeatMaxList {
			bad = append(bad, fmt.Sprintf("more than %d PRs: #%d and after", GoalBeatMaxList, n))
			break
		}
		have[n] = true
		list = append(list, n)
	}
	return list, bad
}
