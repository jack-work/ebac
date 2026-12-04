package prbody

import (
	"regexp"
	"strings"
)

// Unmapped prose (#92s): a body taken into the renderer from outside (read
// into the form from GitHub, or a body a seat filled the form from) may
// carry prose no slot holds. The renderer would write it away silently (a
// template comment in its place). Unmapped names each such line against the
// body the renderer is about to write, so the render fails closed until a
// slot holds it (or a seat acks its loss).
//
// Matching is exact, line by line, after normalization on both sides
// (markdown emphasis, links, code ticks, list and box markers, HTML comments
// and repeated whitespace dropped): a line is held when the rendered body
// has the same line, or, for a "<head> BEFORE: <b> AFTER: <a>" line, when
// it has each of its three parts (the readable render's split, style.go),
// and the other way round (a split body's parts against a plain render's
// line). No substring is ever enough: "Tests: no" is not held by "Tests:
// old". Headings, rules, the stamp, the enroll line and the signature are
// structure, not prose: never named.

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

// Unmapped returns the prose lines of body that rendered does not carry,
// each as it reads in body (trimmed), in body order, once each.
func Unmapped(body, rendered string) []string {
	_, rn := proseLines(rendered)
	held := map[string]bool{}
	for _, n := range rn {
		held[n] = true
		if h, b, a, ok := splitBA(n); ok {
			held[strings.TrimSpace(h)], held[b], held[a] = true, true, true
		}
	}
	raw, norm := proseLines(body)
	var out []string
	for i, n := range norm {
		if held[n] {
			continue
		}
		if h, b, a, ok := splitBA(n); ok && held[strings.TrimSpace(h)] && held[b] && held[a] {
			continue
		}
		out = append(out, raw[i])
	}
	return out
}

// ProseLines are the prose lines of body that Unmapped would judge: raw
// (trimmed), in body order, once each.
func ProseLines(body string) []string {
	raw, _ := proseLines(body)
	return raw
}
