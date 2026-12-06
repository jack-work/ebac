// Package praxis is the praxis issue standard as code: the schema of a praxis issue's entity form
// (praxis.topic, k, n, parent, summary, delivers, status, assignee, prs[], children[]), the
// validator that refuses a form breaking the standard, and the renderer of every text GitHub shows
// for it (title, body, claim, status, split and done comments). The gh-cache sync renders from
// here and turns a refusal into sync.alarm.praxis.<rule>; the standard's doc is generated from
// here (GenDoc), so the doc cannot drift from what is posted.
package praxis

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Status is an issue's praxis status.
type Status string

const (
	Claimed    Status = "claimed"
	Split      Status = "split"
	InProgress Status = "in-progress"
	Handoff    Status = "handoff" // integrated on a dev branch; queued for whoever opens the PR (August E4)
	PROpen     Status = "pr-open"
	Done       Status = "done"
	Resolved   Status = "resolved" // closed with a reason, not by a PR (August E3)
)

// Foreign is the state of a GitHub issue with no praxis keys (not August): the empty status. It is
// a from-state of ValidateEdge only; no form carries it.
const Foreign Status = ""

// Statuses lists every status in order of a normal run.
var Statuses = []Status{Claimed, Split, InProgress, Handoff, PROpen, Done, Resolved}

func (s Status) valid() bool {
	for _, v := range Statuses {
		if s == v {
			return true
		}
	}
	return false
}

// Child is one entry of a parent's child list.
type Child struct {
	Number  int    `json:"number,omitempty"`
	K       int    `json:"k"`
	Summary string `json:"summary"`
	Status  Status `json:"status"`
	ID      string `json:"id,omitempty"`
	State   string `json:"state,omitempty"`
	Form    string `json:"form,omitempty"`
}

const ChildPending = "pending"

// Issue is a praxis issue's entity form (the praxis.* keys).
type Issue struct {
	Number     int    `json:"number,omitempty"` // 0 until GitHub created it
	Topic      string `json:"topic"`
	K          int    `json:"k"`
	N          int    `json:"n"`
	Parent     int    `json:"parent,omitempty"`
	ParentForm string `json:"parent_form,omitempty"`
	Summary    string `json:"summary"`
	Delivers   string `json:"delivers"`
	Status     Status `json:"status"`
	// Reason is why a resolved issue was closed: obsolete, superseded:#N, wont-do or problem. Set
	// with status resolved and never otherwise (rule bad_reason).
	Reason   string  `json:"reason,omitempty"`
	Assignee string  `json:"assignee,omitempty"`
	PRs      []int   `json:"prs,omitempty"`
	Children []Child `json:"children,omitempty"`
	// Contract is the optional body of the issue's "## Contract" section (issue template keys,
	// one per line), rendered verbatim under the heading.
	Contract string `json:"contract,omitempty"`
	// ID is the new-issue id (12 hex); the body carries it as a hidden marker so a retried
	// create adopts the issue it already made.
	ID string `json:"id,omitempty"`
	// Queue is the team queue form (@ and 32 hex) whose work entry the sync posts when the issue is
	// created (#165, August auto-requeue); the praxis CLI copies a parent's into each new child. Not
	// rendered: it routes work, GitHub never shows it.
	Queue string `json:"queue,omitempty"`

	// The optional quality keys (#94), each rendered as its own section of the body. LiveChange
	// ("yes" or "no") is required when an issue is created (ValidateNew); "yes" (the piece changes
	// live behaviour) then needs Repro, Verify and Risks. An issue created before the key existed
	// carries none of them and still validates.
	LiveChange    string         `json:"live_change,omitempty"`
	Repro         string         `json:"repro,omitempty"`
	Evidence      *Evidence      `json:"evidence,omitempty"`
	Files         []string       `json:"files,omitempty"`
	Verify        []string       `json:"verify,omitempty"` // exact commands, one per entry
	MustNotBreak  []string       `json:"must_not_break,omitempty"`
	Size          string         `json:"size,omitempty"`
	Risks         []string       `json:"risks,omitempty"`
	Assumptions   []Assumption   `json:"assumptions,omitempty"`
	CriticalPaths []CriticalPath `json:"critical_paths,omitempty"`

	// Path is where the node sits in its tree (#157): one step per ancestor PIECE, root first,
	// each that piece's own [k-n]. A root-level node has none; an issue 0 under piece [2-5] and its
	// own pieces carry [{2 5}]. The title renders every step before the node's own [k-n]
	// ([topic][2-5][1-3] ...), so a reader tells a child from a sibling. The sync derives it from
	// the parent chain (AncestorPath); a form may also carry it as praxis.path.
	Path []Step `json:"path,omitempty"`

	// PosN is the n of the stack this piece sits in when it differs from its own form's n
	// (titlen-b): a piece split before the split rule moved to issue 0s carries its CHILDREN's stack
	// size as praxis.n, so its place in its issue 0 (own [k-n], 'Stack: k of n') comes from the
	// issue 0 (PositionN) while its stored n stays its children's range. Set by the sync, never
	// stored; 0 = use N.
	PosN int `json:"-"`

	// The leaf sections (#157 part B, the leaf shape): a new LEAF (a piece, k >= 1, with no
	// children) and a piece rewritten by adopt carry all of them, with Files, Verify, Must not
	// break, Size and Risks above. Needs may be ["none"]; Mutation is the change that must turn the
	// Verify commands red and how it is reverted ("none: <reason>" for a piece with no code).
	Needs    []string `json:"needs,omitempty"`
	Mutation string   `json:"mutation,omitempty"`
	Why      string   `json:"why,omitempty"`
	Approach string   `json:"approach,omitempty"`
}

// Step is one ancestor piece's place in its stack: [k-n].
type Step struct {
	K int `json:"k"`
	N int `json:"n"`
}

// PositionN is piece i's n in the stack it sits in. A piece directly under an issue 0 takes that
// issue 0's n (the validated stack size: k_over_parent_n checks against it): a piece split before
// the split rule moved to issue 0s carries its children's count as its own n (live 12-04: piece 3
// of 7 read [3-11]). Elsewhere (a piece under a piece, an unknown parent, an issue 0 itself, a
// parent with no n) i keeps its own n.
func PositionN(i Issue, parent *Issue) int {
	if i.K >= 1 && parent != nil && parent.K == 0 && parent.N >= 1 {
		return parent.N
	}
	return i.N
}

// ownN is the n of i's own [k-n] and 'Stack: k of n': its position n when the sync set one.
func ownN(i Issue) int {
	if i.PosN >= 1 {
		return i.PosN
	}
	return i.N
}

// AncestorPath is the path of an issue whose ancestors, nearest first, are chain: each ancestor
// piece (k >= 1) contributes its own [k-n], root first; an issue 0 contributes nothing.
func AncestorPath(chain []Issue) []Step {
	var path []Step
	for n := len(chain) - 1; n >= 0; n-- {
		if a := chain[n]; a.K >= 1 {
			var parent *Issue
			if n+1 < len(chain) {
				parent = &chain[n+1]
			}
			path = append(path, Step{K: a.K, N: PositionN(a, parent)})
		}
	}
	return path
}

// Evidence is the measurement behind an issue: the query that finds the cases, its window and
// the counts it returned.
type Evidence struct {
	Query  string `json:"query,omitempty"`
	Window string `json:"window,omitempty"`
	Counts string `json:"counts,omitempty"`
}

// Proof is how far a load-bearing assumption is proven.
type Proof string

const (
	Proven   Proof = "proven"
	Unproven Proof = "unproven"
	Refuted  Proof = "refuted"
)

// Proofs lists every proof status.
var Proofs = []Proof{Proven, Unproven, Refuted}

func (p Proof) valid() bool {
	for _, v := range Proofs {
		if p == v {
			return true
		}
	}
	return false
}

// Assumption is one load-bearing assumption, its proof status and where the proof (or its
// absence) is recorded.
type Assumption struct {
	Text  string `json:"text"`
	Proof Proof  `json:"proof"`
	Ref   string `json:"ref,omitempty"`
}

// CriticalPath is one code path the change touches: what changes there and the evidence.
type CriticalPath struct {
	Path     string `json:"path"`
	Change   string `json:"change,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// LiveChange values.
const (
	LiveYes = "yes"
	LiveNo  = "no"
)

// Marker renders the hidden praxis-id marker the body ends with.
func Marker(id string) string { return "<!-- praxis-id: " + id + " -->" }

// ParentState is what the validator needs to know about an issue's parent.
type ParentState struct {
	Number int
	Open   bool
	Status Status
	// N is the parent's n (its stack size); 0 when the caller does not know it.
	N int
}

// FromForm reads the praxis keys of an entity form: either a nested {"praxis": {...}} object (as
// `figaro form -j` prints dotted keys) or flat "praxis.<key>" entries.
func FromForm(form map[string]any) (Issue, error) {
	src := map[string]any{}
	if p, ok := form["praxis"].(map[string]any); ok {
		src = p
	}
	for k, v := range form {
		if strings.HasPrefix(k, "praxis.") {
			src[strings.TrimPrefix(k, "praxis.")] = v
		}
	}
	if ch, ok := src["children"].([]any); ok {
		norm := make([]any, 0, len(ch))
		for _, c := range ch {
			switch v := c.(type) {
			case float64:
				norm = append(norm, map[string]any{"number": v})
			case string:
				n, _ := strconv.Atoi(strings.TrimPrefix(v, "#"))
				norm = append(norm, map[string]any{"number": float64(n)})
			default:
				norm = append(norm, v)
			}
		}
		src["children"] = norm
	}
	for _, k := range []string{"files", "verify", "must_not_break", "risks", "needs"} {
		if v, ok := src[k].(string); ok {
			src[k] = []any{v}
		}
	}
	for _, k := range []string{"k", "n", "parent", "number"} {
		if v, ok := src[k].(string); ok {
			n, err := strconv.Atoi(strings.TrimPrefix(v, "#"))
			if err != nil {
				return Issue{}, fmt.Errorf("praxis form: %s: %q is not a number", k, v)
			}
			src[k] = float64(n)
		}
	}
	b, err := json.Marshal(src)
	if err != nil {
		return Issue{}, err
	}
	var i Issue
	if err := json.Unmarshal(b, &i); err != nil {
		return Issue{}, fmt.Errorf("praxis form: %w", err)
	}
	if n, ok := form["number"]; ok && i.Number == 0 {
		switch v := n.(type) {
		case float64:
			i.Number = int(v)
		case string:
			i.Number, _ = strconv.Atoi(v)
		}
	}
	return i, nil
}
