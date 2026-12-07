package ghcache

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jack-work/ebac/sdk/plugin"
	"github.com/jack-work/ebac/sdk/prbody"
)

// merge_ready: one computed key on every PR entity form of a repo with a body
// schema, the one thing the board and the seats read to know a PR may merge:
//
//	merge_ready = {ready, head, missing: [...]}
//
// ready when nothing is missing at the head read:
//   - ENROLLED only: the body slots pass the schema's merge rules (Check with
//     ForMerge: a code owner's risk confirmation when the risk is not none,
//     the generator's proof of build), over the PR's changed paths;
//   - every merge pipeline that ran is green at the head; a red one a seat
//     cites as main-side red (form merge.main_red.<pipeline> = the main run)
//     is named, not missing; none ran: the body must say no pipeline queues
//     its paths (unenrolled: missing);
//   - every required check (the code-owner gate) is green;
//   - Approvals human approvals (not the author, not a listed bot) on the
//     head commit;
//   - no reviewer's newest decisive review is CHANGES_REQUESTED.
// Unenrolled PRs get the CI, approval and review parts only.

// MergeRules are a schema's merge section.
type MergeRules struct {
	Pipelines []string `json:"pipelines"` // check names of the PR pipelines
	Checks    []string `json:"checks"`    // other checks that must be green (code owners)
	Approvals int      `json:"approvals"`
	Bots      []string `json:"bots"` // reviewer logins that are not humans
	// ProofSlot is the body slot that says no pipeline queues the paths
	// ("" = proof_of_build).
	ProofSlot string `json:"proof_slot,omitempty"`
}

var noPipelineRE = regexp.MustCompile(`(?i)^none\s*[-—–]\s*no pipeline queues\s+\S`)

func mergeRules(sc *prbody.Schema) *MergeRules {
	if sc == nil || len(sc.Merge) == 0 {
		return nil
	}
	var m MergeRules
	if json.Unmarshal(sc.Merge, &m) != nil {
		return nil
	}
	return &m
}

// mainRed is the form's merge.main_red: a seat's citation, by pipeline, of
// the main run red the same way, for one head:
// merge.main_red.<pipeline> = {head, run}. A citation for another head
// counts for nothing (a new head is judged anew).
func mainRed(fv *formView, head string) map[string]string {
	out := map[string]string{}
	if fv == nil || len(fv.mergeRaw) == 0 {
		return out
	}
	var m struct {
		MainRed map[string]struct {
			Head string `json:"head"`
			Run  string `json:"run"`
		} `json:"main_red"`
	}
	_ = json.Unmarshal(fv.mergeRaw, &m)
	for k, v := range m.MainRed {
		if v.Head == head && head != "" && strings.TrimSpace(v.Run) != "" {
			out[k] = strings.TrimSpace(v.Run)
		}
	}
	return out
}

// MergeReady is the merge_ready key.
type MergeReady struct {
	Ready   bool     `json:"ready"`
	Head    string   `json:"head"`
	Missing []string `json:"missing,omitempty"`
	Notes   []string `json:"notes,omitempty"` // what counts despite red (a cited main-side red)
}

// mergeNotReady is the write that takes merge_ready down from the marks alone
// when a PR's CI goes from settled to unsettled with no FORM field moved (a
// re-run, a late check: planner 12-03, #71gg D4 N1): no deep read; the
// settle reads the PR deep and computes the key whole again. ok is false for
// an issue, a PR not open, a PR without a form, or a repo without merge rules.
func (s *syncer) mergeNotReady(k string, e *Entity, m Mark) (plugin.FormWrite, bool) {
	if e.Kind == KindIssue || m.State != "OPEN" {
		return plugin.FormWrite{}, false
	}
	if _, held := s.children[k]; !held || mergeRules(s.schemaFor(e.Repo)) == nil {
		return plugin.FormWrite{}, false
	}
	raw := mustJSON(MergeReady{Head: m.Head, Missing: []string{fmt.Sprintf("checks running at head (%s): read again when they settle", m.Checks)}})
	e.Digest += "|merge-down" // the settle's deep read writes merge_ready again, whatever it computes
	return plugin.FormWrite{Key: k, Set: map[string]json.RawMessage{"merge_ready": raw}}, true
}

// mergeReady computes the key for one PR read deep this round (nil: the repo
// has no body schema or merge rules).
func (s *syncer) mergeReady(k string, e *Entity, pr *PR, g GH, fv *formView) json.RawMessage {
	if e.Kind == KindIssue || pr == nil || pr.State != "OPEN" {
		return nil
	}
	sc := s.schemaFor(e.Repo)
	rules := mergeRules(sc)
	if rules == nil {
		return nil
	}
	m := MergeReady{Head: g.Head}
	miss := func(f string, a ...any) { m.Missing = append(m.Missing, fmt.Sprintf(f, a...)) }
	author := strings.ToLower(g.Author)
	enrolled := e.PB != nil
	var slots prbody.Values
	if enrolled {
		var err error
		if fv != nil {
			slots, err = pbValues(fv.bodyRaw)
		}
		switch fr, rerr := s.readPR(e.Repo, e.N); {
		case err != nil:
			miss("body: the form's slots are unreadable")
		case rerr != nil:
			miss("body: the changed files could not be read (%s)", cut(rerr.Error(), 80))
		case fr.More:
			miss("body: more than %d changed files", MaxPRFiles)
		default:
			_, refs := sc.Check(prbody.Input{Values: slots, ChangedPaths: fr.Paths, Author: fr.Author, ForMerge: true, PR: e.N})
			for _, r := range refs {
				miss("body: %s", r)
			}
		}
	}
	red := mainRed(fv, g.Head)
	ran := 0
	for _, name := range rules.Pipelines {
		c := g.Checks[name]
		if c == nil {
			continue // not queued by these paths
		}
		ran++
		switch {
		case c.State == "pass":
		case red[name] != "" && c.State == "fail":
			m.Notes = append(m.Notes, fmt.Sprintf("pipeline %s: red at head, main-side red cited (%s)", name, red[name]))
		default:
			miss("pipeline %s: %s at head", name, c.State)
		}
	}
	if ran == 0 {
		slot := rules.ProofSlot
		if slot == "" {
			slot = "proof_of_build"
		}
		proof, _ := slots[slot].(string)
		if !enrolled || !noPipelineRE.MatchString(strings.TrimSpace(proof)) {
			miss("no PR pipeline ran at head")
		}
	}
	for _, name := range rules.Checks {
		if c := g.Checks[name]; c == nil || c.State != "pass" {
			state := "absent"
			if c != nil {
				state = c.State
			}
			miss("check %s: %s at head", name, state)
		}
	}
	if read := len(g.Threads) + g.ThreadsResolvedCut; g.ThreadsTotal > read {
		miss("threads truncated: %d of %d read", read, g.ThreadsTotal) // #116: an unread thread may be open
	}
	// Each reviewer's newest decisive review, however old (GitHub's latest
	// opinionated reviews); the cache's own when the read has none.
	type opinion struct{ who, state, sha, body string }
	var ops []opinion
	if len(pr.Opinions.Nodes) > 0 {
		for _, o := range pr.Opinions.Nodes {
			op := opinion{who: strings.ToLower(login(o.Author)), state: o.State, body: o.Body}
			if o.Commit != nil {
				op.sha = o.Commit.Oid
			}
			ops = append(ops, op)
		}
		if pr.Opinions.TotalCount > len(pr.Opinions.Nodes) {
			miss("more reviewers (%d) than read (%d)", pr.Opinions.TotalCount, len(pr.Opinions.Nodes))
		}
	} else {
		for who, r := range g.Reviews {
			ops = append(ops, opinion{who: who, state: r.State, sha: r.Sha})
		}
	}
	var approvers, blockers []string
	for _, o := range ops {
		bot := strings.HasSuffix(o.who, "[bot]") || slices.ContainsFunc(rules.Bots, func(b string) bool { return strings.EqualFold(b, o.who) }) ||
			onBehalf.MatchString(o.body) // an automation's stamp under a person's credential
		switch {
		case o.state == "CHANGES_REQUESTED":
			blockers = append(blockers, o.who)
		case o.state == "APPROVED" && o.sha == g.Head && !bot && o.who != author:
			approvers = append(approvers, o.who)
		}
	}
	switch pr.ReviewDecision {
	case "CHANGES_REQUESTED":
		miss("GitHub's review decision: changes requested")
	case "REVIEW_REQUIRED":
		miss("GitHub's review decision: a review is required")
	}
	sort.Strings(blockers)
	for _, who := range blockers {
		miss("changes requested by %s", who)
	}
	if len(approvers) < rules.Approvals {
		miss("human approvals at head: %d of %d", len(approvers), rules.Approvals)
	}
	m.Ready = len(m.Missing) == 0
	return mustJSON(m)
}
