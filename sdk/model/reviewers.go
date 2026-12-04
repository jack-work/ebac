package model

import (
	"slices"
	"strings"
)

// Reviewers are the review identities ebac's GitHub parsers read (#147b). The
// fleet's TRUSTED config supplies them per critic (Authority.Reviewers); public
// ebac names none. Logins compare case-insensitively.
type Reviewers struct {
	// Architect are the logins whose APPROVED / CHANGES_REQUESTED reviews
	// are architect verdicts (a bot, and the person its review lands under).
	Architect []string `json:"architect"`
	// Approver is the ONE login whose APPROVED review counts as a bot approval and supersedes an architect
	// REQUEST_CHANGES (the architect bot's approvals land under it). Distinct from Architect: the bot's own login
	// reviews are verdicts, never an override (review B1).
	Approver string `json:"approver"`
	// Agent is the reviewer whose decisive reviews count only when stamped
	// as submitted on the owner's behalf.
	Agent string `json:"agent"`
	// Automaton is the automation reviewer (its decisive reviews).
	Automaton string `json:"automaton"`
	// Named is the human reviewer whose "Verdict:" and "Tally:" lines are read.
	Named string `json:"named"`
	// Lair are the peer reviewers' names in "## <name> ... at <sha>" rulings.
	Lair []string `json:"lair"`
}

// Missing names the empty fields (all of them for a nil r): a parser refuses
// to run on a partial identity set rather than silently skip a reviewer.
func (r *Reviewers) Missing() []string {
	if r == nil {
		return []string{"reviewers"}
	}
	var m []string
	if len(r.Architect) == 0 || slices.Contains(r.Architect, "") {
		m = append(m, "reviewers.architect")
	}
	if r.Approver == "" {
		m = append(m, "reviewers.approver")
	}
	if r.Agent == "" {
		m = append(m, "reviewers.agent")
	}
	if r.Automaton == "" {
		m = append(m, "reviewers.automaton")
	}
	if r.Named == "" {
		m = append(m, "reviewers.named")
	}
	if len(r.Lair) == 0 || slices.Contains(r.Lair, "") {
		m = append(m, "reviewers.lair")
	}
	return m
}

// IsArchitect says whether login is one of the architect logins.
func (r *Reviewers) IsArchitect(login string) bool {
	if r == nil {
		return false
	}
	for _, a := range r.Architect {
		if SameLogin(a, login) {
			return true
		}
	}
	return false
}

// SameLogin compares two logins as GitHub does (case-insensitively); an empty login (a deleted account's null author)
// never matches anything (review B2).
func SameLogin(a, b string) bool { return a != "" && b != "" && strings.EqualFold(a, b) }
