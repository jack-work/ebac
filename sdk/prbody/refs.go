package prbody

import (
	"regexp"
	"strings"
)

// Closing references (#92k): a refs slot holds the issues a PR closes, ["#N", ...], and renders each as its own
// "Fixes #N" line, so GitHub's auto-close, closingIssuesReferences and praxis "issue done" keep the PR linked through
// every render. A strict read takes the lines back; a loose read (enrolling or importing a body that does not follow
// the template) takes every closing keyword GitHub reads (fix/fixes/fixed, close/closes/closed, resolve/resolves/
// resolved, an optional colon, then #N) anywhere in the body outside fenced code, so enrolling never drops one.

// TypeRefs is a slot of closing references.
const TypeRefs = "refs"

var (
	refRE     = regexp.MustCompile(`^#[1-9][0-9]*$`)
	refLine   = regexp.MustCompile(`^Fixes (#[1-9][0-9]*)$`)
	// a closing keyword anywhere GitHub reads one ("This PR fixes #5.", "Fixes: #5", "- Fixes #5", "fixes #5, fixes #6")
	looseRefs = regexp.MustCompile(`(?i)\b(?:fix(?:es|ed)?|close[sd]?|resolve[sd]?):?[ \t]+(#[1-9][0-9]*)\b`)
	// fenced code (GitHub closes nothing named inside it)
	fences = []*regexp.Regexp{
		regexp.MustCompile("(?ms)^[ \t]*```.*?^[ \t]*```[^\n]*$"),
		regexp.MustCompile("(?ms)^[ \t]*~~~.*?^[ \t]*~~~[^\n]*$"),
	}
)

// refsText renders the refs: one "Fixes #N" line each.
func refsText(refs []string) string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = "Fixes " + r
	}
	return strings.Join(out, "\n")
}

// refsOf reads "Fixes #N" lines back (false: a line that is not one).
func refsOf(raw string) ([]string, bool) {
	var out []string
	for _, ln := range strings.Split(strings.TrimSpace(raw), "\n") {
		m := refLine.FindStringSubmatch(strings.TrimSpace(ln))
		if m == nil {
			return nil, false
		}
		out = append(out, m[1])
	}
	return out, true
}

// findRefs is the loose read: every closing line anywhere in the body, in order, once each.
func findRefs(body string) (string, bool) {
	seen := map[string]bool{}
	var refs []string
	for _, f := range fences {
		body = f.ReplaceAllString(body, "")
	}
	for _, m := range looseRefs.FindAllStringSubmatch(body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			refs = append(refs, m[1])
		}
	}
	if len(refs) == 0 {
		return "", false
	}
	return refsText(refs), true
}
