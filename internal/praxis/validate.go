package praxis

import (
	"fmt"
	"regexp"
	"strings"
)

// Rule names one way a form breaks the standard; the sync raises sync.alarm.praxis.<rule>.
type Rule string

const (
	RuleBadTopic             Rule = "bad_topic"
	RuleNOutOfRange          Rule = "n_out_of_range"
	RuleKOutOfRange          Rule = "k_out_of_range"
	RuleNoParent             Rule = "no_parent"
	RuleSelfParent           Rule = "self_parent"
	RuleParentClosed         Rule = "parent_closed"
	RuleParentDone           Rule = "parent_done"
	RuleEmptySummary         Rule = "empty_summary"
	RuleEmptyDelivers        Rule = "empty_delivers"
	RuleBadStatus            Rule = "bad_status"
	RuleSplitWithoutChildren Rule = "split_without_children"
	RuleChildOutOfRange      Rule = "child_out_of_range"
	RuleKOverParentN         Rule = "k_over_parent_n"
	RuleDoneWithoutPRs       Rule = "done_without_prs"
	RuleNoLiveChange         Rule = "no_live_change"
	RuleBadLiveChange        Rule = "bad_live_change"
	RuleLiveChangeIncomplete Rule = "live_change_incomplete"
	RuleBadAssumption        Rule = "bad_assumption"
	RuleBadCriticalPath      Rule = "bad_critical_path"
	RuleLeafIncomplete       Rule = "leaf_incomplete"
	RuleBadEdge              Rule = "bad_edge"
	RuleBadReason            Rule = "bad_reason"
	RuleBadQueue             Rule = "bad_queue"
)

// Refusal is the validator's typed error.
type Refusal struct {
	Rule   Rule
	Detail string
}

func (r *Refusal) Error() string { return "praxis: " + string(r.Rule) + ": " + r.Detail }

// AlarmKey is the entity-form key the sync writes for this refusal.
func (r *Refusal) AlarmKey() string { return "sync.alarm.praxis." + string(r.Rule) }

// Validate refuses an issue form that breaks the standard. parent is nil when the issue names no
// parent or the parent's state is unknown to the caller (then only the form itself is checked).
func Validate(i Issue, parent *ParentState) error {
	refuse := func(r Rule, f string, a ...any) error { return &Refusal{Rule: r, Detail: fmt.Sprintf(f, a...)} }
	topic := strings.TrimSpace(i.Topic)
	if topic == "" || strings.ContainsAny(topic, "[]\n") {
		return refuse(RuleBadTopic, "topic %q must be non-empty, one line, without brackets", i.Topic)
	}
	if i.N < 1 {
		return refuse(RuleNOutOfRange, "n = %d, must be at least 1", i.N)
	}
	if i.K < 0 || i.K > i.N {
		return refuse(RuleKOutOfRange, "k = %d, must be 0 (the issue 0 of its stack) up to n = %d", i.K, i.N)
	}
	if i.K >= 1 && i.Parent == 0 {
		return refuse(RuleNoParent, "a child ([%d-%d]) needs its parent issue", i.K, i.N)
	}
	if i.Parent != 0 && i.Parent == i.Number {
		return refuse(RuleSelfParent, "#%d names itself as parent", i.Number)
	}
	if parent != nil && i.Parent != 0 {
		if !parent.Open {
			return refuse(RuleParentClosed, "parent #%d is closed", parent.Number)
		}
		if parent.Status.Terminal() {
			return refuse(RuleParentDone, "parent #%d is %s", parent.Number, parent.Status)
		}
		// #71hh: a piece's k past its parent's n (a split that left n stale); 0 = n unknown
		if parent.N > 0 && i.K > parent.N {
			return refuse(RuleKOverParentN, "child #%d has k = %d, but its parent #%d has n = %d", i.Number, i.K, parent.Number, parent.N)
		}
	}
	if strings.TrimSpace(i.Summary) == "" {
		return refuse(RuleEmptySummary, "summary is empty")
	}
	if strings.TrimSpace(i.Delivers) == "" {
		return refuse(RuleEmptyDelivers, "delivers is empty")
	}
	if !i.Status.valid() {
		return refuse(RuleBadStatus, "status %q is not one of %v", i.Status, Statuses)
	}
	if i.Status == Split && len(i.Children) == 0 {
		return refuse(RuleSplitWithoutChildren, "status split with no children")
	}
	for _, c := range i.Children {
		if c.K < 1 || c.K > i.N {
			return refuse(RuleChildOutOfRange, "child #%d has k = %d, outside 1..%d", c.Number, c.K, i.N)
		}
	}
	if err := validateQuality(i); err != nil {
		return err
	}
	if i.Status == Done && len(i.PRs) == 0 {
		allTerminal := len(i.Children) > 0
		for _, c := range i.Children {
			if !c.Status.Terminal() {
				allTerminal = false
			}
		}
		if !allTerminal {
			return refuse(RuleDoneWithoutPRs, "done needs its PRs, or (for a split issue) every child done or resolved")
		}
	}
	if err := validateReason(i); err != nil {
		return err
	}
	return nil
}

// Terminal reports whether no edge leaves s (done, resolved).
func (s Status) Terminal() bool { return s == Done || s == Resolved }

// edges is the August transition table (design 2026/12/04 august-praxis section 1, with the
// strategist's 12-04 rulings): for each from-state, the statuses it may move to, forward edges first,
// then back edges, then resolved. Every status a form carries has a row; a terminal row is empty. A
// rewrite to the same status (a retry, or adding a PR) is not an edge and is allowed.
var edges = map[Status][]Status{
	Foreign:    {Claimed},                      // E1: a non-August issue becomes a root
	Claimed:    {Split, InProgress, Resolved},  // E2 split; E4 start; E3 resolve
	Split:      {Done, Resolved},               // done when every child is terminal (the sync)
	InProgress: {Handoff, PROpen, Resolved},    // E4 handoff; pr-open by hand until piece 4 (#168) sets it from the PR
	Handoff:    {PROpen, InProgress, Resolved}, // the PR opened; back: the implementer bounced it
	PROpen:     {Done, Handoff, Resolved},      // the PR merged; back: the PR closed unmerged
	Done:       nil,
	Resolved:   nil,
}

// Next lists the statuses from may move to: forward, then back, then resolved.
func Next(from Status) []Status { return edges[from] }

// ValidateEdge refuses a status change the transition table does not allow, naming the edge
// (rule bad_edge). An unknown status on either side is bad_status. to == from is allowed.
func ValidateEdge(from, to Status) error {
	refuse := func(r Rule, f string, a ...any) error { return &Refusal{Rule: r, Detail: fmt.Sprintf(f, a...)} }
	if from != Foreign && !from.valid() {
		return refuse(RuleBadStatus, "from-status %q is not one of %v", from, Statuses)
	}
	if !to.valid() {
		return refuse(RuleBadStatus, "status %q is not one of %v", to, Statuses)
	}
	if to == from {
		return nil
	}
	next := edges[from]
	for _, s := range next {
		if s == to {
			return nil
		}
	}
	if len(next) == 0 {
		return refuse(RuleBadEdge, "%s -> %s: %s is terminal; no edge leaves it", edgeName(from), edgeName(to), edgeName(from))
	}
	names := make([]string, len(next))
	for k, s := range next {
		names[k] = string(s)
	}
	return refuse(RuleBadEdge, "%s -> %s: from %s the legal next statuses are %s", edgeName(from), edgeName(to), edgeName(from), strings.Join(names, ", "))
}

func edgeName(s Status) string {
	if s == Foreign {
		return "foreign"
	}
	return string(s)
}

// Reasons a resolved issue may carry; superseded names the issue that replaces it.
const (
	ReasonObsolete = "obsolete"
	ReasonWontDo   = "wont-do"
	ReasonProblem  = "problem"
)

var supersededRe = regexp.MustCompile(`^superseded:#[1-9][0-9]*$`)

// validateReason: resolved needs one valid reason; any other status carries none.
func validateReason(i Issue) error {
	refuse := func(f string, a ...any) error { return &Refusal{Rule: RuleBadReason, Detail: fmt.Sprintf(f, a...)} }
	if i.Status != Resolved {
		if i.Reason != "" {
			return refuse("status %s carries reason %q; only resolved has a reason", i.Status, i.Reason)
		}
		return nil
	}
	switch r := i.Reason; {
	case r == ReasonObsolete, r == ReasonWontDo, r == ReasonProblem, supersededRe.MatchString(r):
		return nil
	case r == "":
		return refuse("resolved needs a reason: obsolete, superseded:#N, wont-do or problem")
	default:
		return refuse("reason %q is not obsolete, superseded:#N, wont-do or problem", r)
	}
}

// ValidateNew is Validate for an issue being created: it also requires live_change. An issue
// created before live_change existed is never re-validated by this; Validate accepts it.
func ValidateNew(i Issue, parent *ParentState) error {
	if strings.TrimSpace(i.LiveChange) == "" {
		return &Refusal{Rule: RuleNoLiveChange, Detail: "a new issue says whether it changes live behaviour: live_change yes or no"}
	}
	return ValidateUpdate(i, parent)
}

// ValidateUpdate is Validate for a form a seat writes (create, adopt): a LEAF (a piece with no
// children) must also carry every leaf section (#157 part B). The sync's re-render of an existing
// form uses Validate, so an issue created before the sections existed is never refused for them.
func ValidateUpdate(i Issue, parent *ParentState) error {
	if err := Validate(i, parent); err != nil {
		return err
	}
	// #165: a queue is a full form id (the sync posts the work entry there); checked where a seat writes it
	if i.Queue != "" && !queueForm.MatchString(i.Queue) {
		return &Refusal{Rule: RuleBadQueue, Detail: fmt.Sprintf("queue %q is not a form id (@ and 32 hex)", i.Queue)}
	}
	if i.K >= 1 && len(i.Children) == 0 {
		if missing := leafMissing(i); len(missing) > 0 {
			return &Refusal{Rule: RuleLeafIncomplete, Detail: "a piece carries every leaf section; missing: " + strings.Join(missing, ", ")}
		}
	}
	return nil
}

// LeafKeys are the sections a leaf carries (#157 part B, the leaf shape), in the body's order.
var LeafKeys = []string{"why", "approach", "files", "needs", "verify", "mutation", "must_not_break", "size", "risks"}

// leafMissing names the leaf sections i lacks.
func leafMissing(i Issue) []string {
	has := map[string]bool{
		"why":            strings.TrimSpace(i.Why) != "",
		"approach":       strings.TrimSpace(i.Approach) != "",
		"files":          nonEmpty(i.Files) > 0,
		"needs":          nonEmpty(i.Needs) > 0,
		"verify":         nonEmpty(i.Verify) > 0,
		"mutation":       strings.TrimSpace(i.Mutation) != "",
		"must_not_break": nonEmpty(i.MustNotBreak) > 0,
		"size":           strings.TrimSpace(i.Size) != "",
		"risks":          nonEmpty(i.Risks) > 0,
	}
	var missing []string
	for _, k := range LeafKeys {
		if !has[k] {
			missing = append(missing, k)
		}
	}
	return missing
}

// validateQuality checks the optional quality keys (#94).
func validateQuality(i Issue) error {
	refuse := func(r Rule, f string, a ...any) error { return &Refusal{Rule: r, Detail: fmt.Sprintf(f, a...)} }
	switch i.LiveChange {
	case "", LiveNo:
	case LiveYes:
		var missing []string
		if strings.TrimSpace(i.Repro) == "" {
			missing = append(missing, "repro")
		}
		if nonEmpty(i.Verify) == 0 {
			missing = append(missing, "verify")
		}
		if nonEmpty(i.Risks) == 0 {
			missing = append(missing, "risks")
		}
		if len(missing) > 0 {
			return refuse(RuleLiveChangeIncomplete, "live_change yes needs %s", strings.Join(missing, ", "))
		}
	default:
		return refuse(RuleBadLiveChange, "live_change %q is not yes or no", i.LiveChange)
	}
	for n, a := range i.Assumptions {
		if strings.TrimSpace(a.Text) == "" {
			return refuse(RuleBadAssumption, "assumption %d has no text", n+1)
		}
		if !a.Proof.valid() {
			return refuse(RuleBadAssumption, "assumption %d: proof %q is not one of %v", n+1, a.Proof, Proofs)
		}
	}
	for n, c := range i.CriticalPaths {
		if strings.TrimSpace(c.Path) == "" {
			return refuse(RuleBadCriticalPath, "critical path %d names no path", n+1)
		}
	}
	return nil
}

func nonEmpty(xs []string) int {
	n := 0
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			n++
		}
	}
	return n
}

// queueForm is a full form id: a queue names one exactly (#165).
var queueForm = regexp.MustCompile(`^@[0-9a-f]{32}$`)
