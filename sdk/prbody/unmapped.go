package prbody

import (
	"regexp"
	"strings"
)

// Unmapped prose (#92s, #92s2): a body taken into the renderer from outside
// (read into the form from GitHub, or a body a seat filled the form from) may
// carry facts no slot holds. The renderer would write them away silently (a
// template comment in its place). Unmapped names each line whose facts the
// body about to be written does not carry, so the render fails closed until a
// slot holds them (or a seat acks their loss).
//
// A line is judged by its FACT TOKENS (#92s2; #92s's exact line matching
// named every re-laid-out line of a live record (testdata/recorded), so one
// ack of that noise dropped the real loss with it): code spans, #refs,
// numbers of three or more digits, hex shas of 7-40 characters with a digit,
// and snake_case identifiers. A line is lost when one of its tokens appears
// nowhere in the rendered body outside HTML comments, as a whole token: "4410273" is not carried by "44102730", "#14" not by
// "#145". A line with no fact token is never named: a reworded or re-laid-out
// sentence is the seat's to judge, a dropped fact is the alarm's. Headings,
// rules, the stamp, the enroll line and the signature are structure, not
// prose: never named.

var (
	commentRE     = regexp.MustCompile(`<!--.*?-->`)
	commentSpanRE = regexp.MustCompile(`(?s)<!--.*?-->`) // a comment over several lines
	mdLinkRE      = regexp.MustCompile(`\[([^\]]*)\]\([^)\s]*\)`)
	listRE        = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?`)
	spaceRE       = regexp.MustCompile(`\s+`)
	structRE      = regexp.MustCompile(`^(?:#{1,6}\s|-{3,}$|\*{3,}$|_{3,}$|<sub>Agent-authored|Written by \[figaro\]|Agent: figaro/)`)
)

// normProse is one line as compared: no emphasis, link target, code tick,
// list or box marker, HTML comment or repeated whitespace.
func normProse(t string) string {
	t = commentRE.ReplaceAllString(t, "")
	t = mdLinkRE.ReplaceAllString(t, "$1")
	t = strings.NewReplacer("**", "", "__", "", "`", "").Replace(t)
	t = listRE.ReplaceAllString(t, "")
	return strings.TrimSpace(spaceRE.ReplaceAllString(t, " "))
}

// proseLines are body's prose lines: raw (trimmed) with their normalized
// form, in body order, once each, structure and template comments left out.
func proseLines(body string) (raw, norm []string) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = enrollRE.ReplaceAllString(stampRE.ReplaceAllString(body, ""), "")
	body = commentSpanRE.ReplaceAllString(body, "") // a comment spanning lines is template text
	body = footerRE.ReplaceAllString(body, "")
	seen := map[string]bool{}
	for _, ln := range strings.Split(body, "\n") {
		r := strings.TrimSpace(ln)
		if r == "" || structRE.MatchString(r) || seen[r] {
			continue
		}
		n := normProse(r)
		if n == "" {
			continue
		}
		seen[r] = true
		raw, norm = append(raw, r), append(norm, n)
	}
	return raw, norm
}

// Unmapped returns the prose lines of body holding a fact token rendered
// does not carry, each as it reads in body (trimmed), in body order, once
// each.
func Unmapped(body, rendered string) []string {
	carried := commentSpanRE.ReplaceAllString(rendered, "") // a fact only in a comment is not carried
	raw, _ := proseLines(body)
	var out []string
	for _, r := range raw {
		for _, tk := range factTokens(r) {
			if !hasToken(carried, tk) {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

var (
	codeSpanRE = regexp.MustCompile("`([^`\n]+)`")
	factRE     = regexp.MustCompile(`#\d+|\b\d{3,}\b|\b[0-9a-f]{7,40}\b|\b[A-Za-z0-9]+(?:_[A-Za-z0-9]+)+\b`)
	digitRE    = regexp.MustCompile(`\d`)
	hexRE      = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// factTokens are the facts of one line: each code span's text, then each
// #ref standing alone, number of 3+ digits, hex sha (with a digit) and
// snake_case identifier, in and out of code spans.
func factTokens(line string) []string {
	var out []string
	for _, m := range codeSpanRE.FindAllStringSubmatch(line, -1) {
		if c := strings.TrimSpace(m[1]); c != "" {
			out = append(out, c)
		}
	}
	for _, t := range factRE.FindAllString(line, -1) {
		if hexRE.MatchString(t) && !digitRE.MatchString(t) {
			continue // an English word of a-f letters ("defaced") is not a sha
		}
		if t[0] == '#' && !hasToken(line, t) {
			t = t[1:] // a #ref glued to a word (acme/widgets#40109, AB#123456) is no #ref; its number still counts
			if len(t) < 3 || !hasToken(line, t) {
				continue // ... when it is one: 3+ digits standing alone (not AB#12, not #92s2)
			}
		}
		out = append(out, t)
	}
	return out
}

// hasToken: tk occurs in s with no word character (letter, digit, _) right
// before or after it.
func hasToken(s, tk string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], tk)
		if j < 0 {
			return false
		}
		j += i
		e := j + len(tk)
		if (j == 0 || !isWord(s[j-1])) && (e == len(s) || !isWord(s[e])) {
			return true
		}
		i = j + 1
	}
}

func isWord(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// ProseLines are the prose lines of body that Unmapped would judge: raw
// (trimmed), in body order, once each.
func ProseLines(body string) []string {
	raw, _ := proseLines(body)
	return raw
}
