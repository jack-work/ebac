package praxis

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strings"
)

// The CONFESSION step (August: praxis -> confession -> re-praxis). A confession says how what was
// built or learned differs from an issue's plan (its deviations) and RESTRUCTURES the existing
// issue hierarchy so the plan is true again (its ops). The record lives on the stack's issue 0 as
// praxis.confessions[] (newest last, at most MaxConfessions); re-praxis applies the ops through the
// praxis edges and stamps each touched issue's praxis.confessed_by. A confession never creates a
// parallel tree: every op targets an issue of the stack or adds under one (ValidateOps).

// Verdicts.
const (
	AsPlanned = "as-planned"
	Deviated  = "deviated"
)

// MaxConfessions bounds praxis.confessions[] on an issue 0 (the full text lives in the log).
const MaxConfessions = 10

// Deviation kinds.
const (
	DevUnplannedFile = "unplanned-file" // changed, not in the issue's files
	DevDroppedFile   = "dropped-file"   // in the issue's files, not changed
	DevUntestedCheck = "untested-check" // a verify entry whose test file was not touched
	DevDeferred      = "deferred"       // a follow-up / deferred / todo line in the PR body
	DevOpenThread    = "open-thread"    // a review thread left unresolved at merge
	DevNote          = "note"           // stated by the planner (a ruling, a measurement)
)

// Deviation is one way the work differs from the plan.
type Deviation struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref,omitempty"` // a path, a check, a thread path, a PR
	Note string `json:"note,omitempty"`
}

// Op kinds: each is applied through an existing praxis edge.
const (
	OpUpdate   = "update"   // rewrite keys of an existing issue (adopt)
	OpReparent = "reparent" // move an existing piece under another existing issue of the stack
	OpReorder  = "reorder"  // set an existing piece's k
	OpAdd      = "add"      // a new piece under an existing issue of the stack
	OpRetire   = "retire"   // resolve an existing piece with a reason (obsolete, superseded:#N, wont-do, problem)
)

// Op is one restructure operation.
type Op struct {
	Op     string         `json:"op"`
	Issue  int            `json:"issue,omitempty"`  // the target (update, reparent, reorder, retire)
	Parent int            `json:"parent,omitempty"` // reparent: the new parent; add: the parent
	K      int            `json:"k,omitempty"`      // reorder, add: the place
	Keys   map[string]any `json:"keys,omitempty"`   // update: praxis keys to set; add: the new piece's keys
	Reason string         `json:"reason,omitempty"` // retire: the resolved reason
}

// Confession is one entry of praxis.confessions[].
type Confession struct {
	ID            string      `json:"id"`
	At            string      `json:"at"`
	By            string      `json:"by"`
	Trigger       string      `json:"trigger"` // "merge #PR" or "manual: <one line>"
	Issue         int         `json:"issue"`   // the issue the deviations are measured against
	Verdict       string      `json:"verdict"`
	Deviations    []Deviation `json:"deviations,omitempty"`
	Ops           []Op        `json:"ops,omitempty"`
	NoRestructure string      `json:"no_restructure,omitempty"` // why a deviated confession changes nothing
	AppliedAt     string      `json:"applied_at,omitempty"`
}

// Deviations measures a merged change against issue i's plan: the files it changed, the PR body
// and the review threads left open. Paths match exactly, else by base name. The result is sorted.
func Deviations(i Issue, changed []string, prBody string, openThreads []string) []Deviation {
	var out []Deviation
	planned := map[string]bool{}
	base := map[string]bool{}
	for _, f := range i.Files {
		p := firstField(f)
		if p == "" {
			continue
		}
		planned[p] = true
		base[path.Base(p)] = true
	}
	touched := map[string]bool{}
	tbase := map[string]bool{}
	for _, c := range changed {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		touched[c] = true
		tbase[path.Base(c)] = true
		if !planned[c] && !base[path.Base(c)] {
			out = append(out, Deviation{Kind: DevUnplannedFile, Ref: c})
		}
	}
	for p := range planned {
		if !touched[p] && !tbase[path.Base(p)] {
			out = append(out, Deviation{Kind: DevDroppedFile, Ref: p})
		}
	}
	for _, v := range i.Verify {
		if !verifyTouched(v, changed) {
			out = append(out, Deviation{Kind: DevUntestedCheck, Ref: v})
		}
	}
	for _, l := range deferredLines(prBody) {
		out = append(out, Deviation{Kind: DevDeferred, Note: l})
	}
	for _, t := range openThreads {
		out = append(out, Deviation{Kind: DevOpenThread, Ref: t})
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Kind != out[b].Kind {
			return out[a].Kind < out[b].Kind
		}
		return out[a].Ref+out[a].Note < out[b].Ref+out[b].Note
	})
	return out
}

// firstField is a files entry's path: entries read "path: what changes" or "path - what".
func firstField(f string) string {
	f = strings.TrimSpace(f)
	for _, sep := range []string{": ", " - ", " ("} {
		if i := strings.Index(f, sep); i > 0 {
			f = f[:i]
		}
	}
	return strings.Trim(f, "` ")
}

// verifyTouched: some changed test file's name or stem occurs in the verify command.
func verifyTouched(v string, changed []string) bool {
	for _, c := range changed {
		b := path.Base(strings.TrimSpace(c))
		if !strings.Contains(b, "test") && !strings.HasSuffix(path.Dir(c), "tests") {
			continue
		}
		stem := strings.TrimSuffix(b, path.Ext(b))
		stem = strings.TrimSuffix(strings.TrimSuffix(stem, "_test"), "_tests")
		if stem != "" && strings.Contains(v, stem) {
			return true
		}
	}
	return false
}

// deferredLines are the list lines under a Follow-up / Deferred / TODO / Not in this PR heading.
func deferredLines(body string) []string {
	var out []string
	in := false
	for _, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			h := strings.ToLower(strings.TrimLeft(t, "# "))
			in = strings.HasPrefix(h, "follow-up") || strings.HasPrefix(h, "follow up") || strings.HasPrefix(h, "followup") ||
				strings.HasPrefix(h, "deferred") || strings.HasPrefix(h, "todo") || strings.HasPrefix(h, "not in this pr")
			continue
		}
		if in && (strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ")) {
			out = append(out, strings.TrimSpace(t[2:]))
		}
	}
	return out
}

// VerdictOf is as-planned when nothing deviates.
func VerdictOf(devs []Deviation) string {
	if len(devs) == 0 {
		return AsPlanned
	}
	return Deviated
}

// Rules a confession breaks.
const (
	RuleConfessNoOps      Rule = "confess_no_ops"
	RuleConfessUnknown    Rule = "confess_unknown_issue"
	RuleConfessParallel   Rule = "confess_parallel_tree"
	RuleConfessCycle      Rule = "confess_cycle"
	RuleConfessBadOp      Rule = "confess_bad_op"
	RuleConfessBadTrigger Rule = "confess_bad_trigger"
)

// ValidateConfession refuses a confession that is not a praxis onto the existing hierarchy. tree
// holds every issue of the stack by number (the issue 0 and its descendants).
func ValidateConfession(c Confession, tree map[int]Issue) error {
	refuse := func(r Rule, f string, a ...any) error { return &Refusal{Rule: r, Detail: fmt.Sprintf(f, a...)} }
	if !strings.HasPrefix(c.Trigger, "merge #") && !strings.HasPrefix(c.Trigger, "manual: ") {
		return refuse(RuleConfessBadTrigger, "trigger %q must be 'merge #<pr>' or 'manual: <why>'", c.Trigger)
	}
	if _, ok := tree[c.Issue]; !ok {
		return refuse(RuleConfessUnknown, "issue #%d is not in the stack", c.Issue)
	}
	if c.Verdict == Deviated && len(c.Ops) == 0 && strings.TrimSpace(c.NoRestructure) == "" {
		return refuse(RuleConfessNoOps, "a deviated confession restructures the plan (ops) or says why not (no_restructure)")
	}
	parent := map[int]int{}
	for n, is := range tree {
		parent[n] = is.Parent
	}
	kOf := map[int]int{}
	retired := map[int]bool{}
	for n, is := range tree {
		kOf[n] = is.K
		retired[n] = is.Status == Resolved
	}
	touched := map[int]bool{}
	known := func(n int) bool { _, ok := tree[n]; return ok }
	for x, op := range c.Ops {
		switch op.Op {
		case OpUpdate:
			if !known(op.Issue) {
				return refuse(RuleConfessUnknown, "op %d update: #%d is not in the stack", x+1, op.Issue)
			}
			if len(op.Keys) == 0 {
				return refuse(RuleConfessBadOp, "op %d update #%d: no keys", x+1, op.Issue)
			}
			for _, k := range shapeKeys {
				if _, ok := op.Keys[k]; ok {
					return refuse(RuleConfessBadOp, "op %d update #%d: key %q shapes the tree or carries state; use reparent, reorder or retire", x+1, op.Issue, k)
				}
			}
		case OpReparent:
			if !known(op.Issue) || !known(op.Parent) {
				return refuse(RuleConfessUnknown, "op %d reparent #%d under #%d: both must be in the stack", x+1, op.Issue, op.Parent)
			}
			if tree[op.Issue].K == 0 {
				return refuse(RuleConfessParallel, "op %d: #%d is an issue 0; a confession restructures under the existing root", x+1, op.Issue)
			}
			touched[parent[op.Issue]], touched[op.Parent] = true, true
			parent[op.Issue] = op.Parent
			if cycle(parent, op.Issue) {
				return refuse(RuleConfessCycle, "op %d: #%d under #%d makes a cycle", x+1, op.Issue, op.Parent)
			}
		case OpReorder:
			if !known(op.Issue) || op.K < 1 {
				return refuse(RuleConfessBadOp, "op %d reorder #%d to k=%d: an existing piece, k >= 1", x+1, op.Issue, op.K)
			}
			if tree[op.Issue].K == 0 {
				return refuse(RuleConfessParallel, "op %d: #%d is an issue 0; it keeps k 0", x+1, op.Issue)
			}
			kOf[op.Issue] = op.K
			touched[parent[op.Issue]] = true
		case OpAdd:
			if !known(op.Parent) {
				return refuse(RuleConfessUnknown, "op %d add: parent #%d is not in the stack", x+1, op.Parent)
			}
			if op.K < 1 {
				return refuse(RuleConfessParallel, "op %d add: k=%d; a new issue 0 would be a parallel tree", x+1, op.K)
			}
			if s, _ := op.Keys["summary"].(string); strings.TrimSpace(s) == "" {
				return refuse(RuleConfessBadOp, "op %d add: the new piece needs keys.summary", x+1)
			}
			touched[op.Parent] = true
			if minted(tree, OpRequestID(c.ID, x)) { // a re-run: the piece this op asked for exists (and sits in the tree)
				continue
			}
			added := -(x + 1) // a placeholder number for the new piece
			parent[added], kOf[added] = op.Parent, op.K
		case OpRetire:
			if !known(op.Issue) {
				return refuse(RuleConfessUnknown, "op %d retire: #%d is not in the stack", x+1, op.Issue)
			}
			if err := validateReason(Issue{Status: Resolved, Reason: op.Reason}); err != nil {
				return refuse(RuleConfessBadOp, "op %d retire #%d: %v", x+1, op.Issue, err)
			}
			retired[op.Issue] = true
		default:
			return refuse(RuleConfessBadOp, "op %d: unknown op %q (update, reparent, reorder, add, retire)", x+1, op.Op)
		}
	}
	// the tree after the ops: under every parent the ops touched, the live (not retired) pieces hold distinct k
	for p := range touched {
		seen := map[int]int{}
		for n, q := range parent {
			if q != p || retired[n] {
				continue
			}
			if o, dup := seen[kOf[n]]; dup {
				return refuse(RuleConfessBadOp, "after the ops, #%d and #%d both sit at k=%d under #%d", label(o), label(n), kOf[n], p)
			}
			seen[kOf[n]] = n
		}
	}
	return nil
}

// shapeKeys are the praxis keys an update may not set: they shape the tree or carry state, and have their own ops.
var shapeKeys = []string{"parent", "k", "n", "children", "topic", "status", "reason", "number", "id", "queue", "path"}

// label names an issue in a refusal; a placeholder (an op's new piece) reads as 'the new piece'.
func label(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

func cycle(parent map[int]int, n int) bool {
	seen := map[int]bool{}
	for n != 0 {
		if seen[n] {
			return true
		}
		seen[n] = true
		n = parent[n]
	}
	return false
}

// ConfessionComment is the one comment re-praxis posts on the stack's issue 0.
func ConfessionComment(c Confession, sig string) string {
	var b strings.Builder
	switch c.Verdict {
	case AsPlanned:
		fmt.Fprintf(&b, "**Confession:** #%d built as planned (%s).\n", c.Issue, c.Trigger)
	default:
		fmt.Fprintf(&b, "**Confession:** #%d deviated from its plan (%s).\n", c.Issue, c.Trigger)
	}
	if len(c.Deviations) > 0 {
		b.WriteString("\nDeviations:\n")
		for _, d := range c.Deviations {
			b.WriteString("- " + d.Kind)
			if d.Ref != "" {
				b.WriteString(": `" + d.Ref + "`")
			}
			if d.Note != "" {
				b.WriteString(" " + d.Note)
			}
			b.WriteString("\n")
		}
	}
	if len(c.Ops) > 0 {
		b.WriteString("\nRestructured:\n")
		for _, op := range c.Ops {
			b.WriteString("- " + opLine(op) + "\n")
		}
	} else if c.NoRestructure != "" {
		b.WriteString("\nNo restructure: " + c.NoRestructure + "\n")
	}
	b.WriteString("\n" + confessSignature(sig))
	return b.String()
}

func opLine(op Op) string {
	switch op.Op {
	case OpUpdate:
		ks := make([]string, 0, len(op.Keys))
		for k := range op.Keys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return fmt.Sprintf("#%d updated (%s)", op.Issue, strings.Join(ks, ", "))
	case OpReparent:
		return fmt.Sprintf("#%d moved under #%d", op.Issue, op.Parent)
	case OpReorder:
		return fmt.Sprintf("#%d is now piece %d", op.Issue, op.K)
	case OpAdd:
		s, _ := op.Keys["summary"].(string)
		return fmt.Sprintf("new piece %d under #%d: %s", op.K, op.Parent, s)
	case OpRetire:
		return fmt.Sprintf("#%d retired (%s)", op.Issue, op.Reason)
	}
	return op.Op
}

// OpRequestID is the new-issue request id of op idx of confession cid: 12 hex, the same on every run, so a
// re-run of repraxis asks again with it and the sync adopts the issue it already created.
func OpRequestID(cid string, idx int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/op/%d", cid, idx)))
	return hex.EncodeToString(sum[:])[:12]
}

func minted(tree map[int]Issue, id string) bool {
	for _, is := range tree {
		if is.ID == id {
			return true
		}
	}
	return false
}

// confessSignature signs a confession comment: sig, else the praxis Signature.
func confessSignature(sig string) string {
	if s := strings.TrimSpace(sig); s != "" {
		return s
	}
	return Signature
}
