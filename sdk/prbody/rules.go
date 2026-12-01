package prbody

import (
	"regexp"
	"strings"
)

// A value rule returns why the value is invalid ("" = valid).
type rule func(v string) string

var (
	dash        = `\s*[-—–]\s*`
	noneRE      = regexp.MustCompile(`(?i)^none` + dash + `\S`)
	observedRE  = regexp.MustCompile(`(?i)^(?:observed` + dash + `\S|inferred` + dash + `mitigation only` + dash + `\S)`)
	userRE      = regexp.MustCompile(`(?i)^(?:none|possible)` + dash + `\S`)
	riskRE      = regexp.MustCompile(`^\S.*?\bBEFORE\b.+?\bAFTER\b\W*\S`)
	pipelineRE  = regexp.MustCompile(`(?i)^none` + dash + `no pipeline queues\s+\S`)
	runRE       = regexp.MustCompile(`(?i)https?://\S+|\b(?:run|build|pipeline|ado)\s*#?\d{6,}\b`)
	shaRE       = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	pathRE      = regexp.MustCompile(`\S+/\S+|\S+\.md\b`)
	noneNeeded  = regexp.MustCompile(`(?i)^none needed\b`)
	yesRE       = regexp.MustCompile(`(?i)^yes\b`)
	nothingRE   = regexp.MustCompile(`(?i)^nothing\b`)
	loginRE     = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9-]*$`)
	commentOnly = regexp.MustCompile(`^\s*<!--`)
	noneWord    = regexp.MustCompile(`(?i)^none\b`)
	naRE        = regexp.MustCompile(`(?i)^n/a` + dash + `\S`)
)

func isComment(v string) bool { return commentOnly.MatchString(v) }
func isNone(v string) bool    { return noneRE.MatchString(strings.TrimSpace(v)) }

// rules by name (the schema names them; Load refuses an unknown name).
var rules = map[string]rule{
	"observed": func(v string) string {
		if !observedRE.MatchString(v) {
			return "not an observed, or inferred (mitigation only), statement"
		}
		return ""
	},
	"allow_none": func(v string) string {
		if noneWord.MatchString(v) && !noneRE.MatchString(v) {
			return "none without its reason"
		}
		return ""
	},
	"user_facing": func(v string) string {
		if !userRE.MatchString(v) {
			return "neither none nor possible, with its reason"
		}
		return ""
	},
	"risk": func(v string) string {
		if noneRE.MatchString(v) || riskRE.MatchString(v) {
			return ""
		}
		if noneWord.MatchString(v) {
			return "none without its reason"
		}
		return "neither none with its reason nor an area with BEFORE and AFTER"
	},
	"proof_of_build": func(v string) string {
		if pipelineRE.MatchString(v) {
			return ""
		}
		if !runRE.MatchString(v) || !shaRE.MatchString(runRE.ReplaceAllString(v, " ")) {
			return "no run and commit, and not none (no pipeline)"
		}
		return ""
	},
	"docs_record": func(v string) string {
		if noneNeeded.MatchString(v) || pathRE.MatchString(v) {
			return ""
		}
		return "neither a path nor none needed"
	},
	"yes": func(v string) string {
		if !yesRE.MatchString(v) {
			return `not "yes"`
		}
		return ""
	},
	"nothing": func(v string) string {
		if !nothingRE.MatchString(v) {
			return `not "nothing"`
		}
		return ""
	},
	"na_reason": func(v string) string {
		if !naRE.MatchString(v) {
			return "not n/a with its reason"
		}
		return ""
	},
	"owner": func(v string) string {
		if !loginRE.MatchString(v) {
			return "not a login"
		}
		return ""
	},
}

// valueRule applies the comment check, the slot's rule and NotAuthor.
func valueRule(sl Slot, v, author string) string {
	v = strings.TrimSpace(v)
	if isComment(v) {
		return "still the template's comment"
	}
	if sl.Rule != "" {
		if why := rules[sl.Rule](v); why != "" {
			if sl.Hint != "" {
				return why + ": " + sl.Hint
			}
			return why
		}
	}
	if sl.NotAuthor && author != "" && strings.EqualFold(strings.TrimPrefix(v, "@"), strings.TrimPrefix(author, "@")) {
		return "must not be the PR author"
	}
	return ""
}
