package praxis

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

// Deviations measures a merged change against issue i's plan (RED stub: not built yet).
func Deviations(i Issue, changed []string, prBody string, openThreads []string) []Deviation {
	return nil
}

// VerdictOf is as-planned when nothing deviates (RED stub).
func VerdictOf(devs []Deviation) string { return AsPlanned }

// Rules a confession breaks.
const (
	RuleConfessNoOps      Rule = "confess_no_ops"
	RuleConfessUnknown    Rule = "confess_unknown_issue"
	RuleConfessParallel   Rule = "confess_parallel_tree"
	RuleConfessCycle      Rule = "confess_cycle"
	RuleConfessBadOp      Rule = "confess_bad_op"
	RuleConfessBadTrigger Rule = "confess_bad_trigger"
)

// ValidateConfession (RED stub: refuses nothing).
func ValidateConfession(c Confession, tree map[int]Issue) error { return nil }

// ConfessionComment (RED stub).
func ConfessionComment(c Confession, sig string) string { return "" }
