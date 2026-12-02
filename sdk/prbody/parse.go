package prbody

import (
	"fmt"
	"regexp"
	"strings"
)

// Parsed is a body read back into slot values.
type Parsed struct {
	Values Values
	// Strict: the body follows the schema text exactly outside the slots (a
	// rendered body). False: it did not, and the values were found by each
	// slot's label, section and match (an existing body being enrolled or
	// imported); slots not found are absent.
	Strict bool
	// SchemaSHA and FormToken: the stamp's, when the body carries one
	// (FormToken is StampToken of the form it was rendered for, never its id).
	SchemaSHA, FormToken string
	// Enroll: the body carries a stamp or "<!-- prbody:enroll -->".
	Enroll bool
	// Styled: the body is the readable render (style.go), read strictly.
	Styled bool
	// Ambiguous are the slots a loose read left empty because the body
	// names them more than once (never guessed between), with why.
	Ambiguous []Ambiguity
}

// Ambiguity is one slot a loose read could not place.
type Ambiguity struct {
	Key string `json:"key"`
	Why string `json:"why"`
}

var (
	stampRE  = regexp.MustCompile(`(?m)^[ \t]*<!-- prbody:([0-9a-f]+):([0-9a-f]{12}) -->[ \t]*$\n?`)
	enrollRE = regexp.MustCompile(`(?m)^[ \t]*<!-- prbody:enroll -->[ \t]*$\n?`)
)

func (s *Schema) compile(text string, styled bool) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString(`\A`)
	text = strings.TrimRight(text, "\n")
	last := 0
	for _, loc := range marker.FindAllStringSubmatchIndex(text, -1) {
		b.WriteString(regexp.QuoteMeta(text[last:loc[0]]))
		sl := s.Slots[text[loc[4]:loc[5]]]
		switch {
		case sl.Type == TypeBox:
			b.WriteString(`\[([ xX])\]`)
		case sl.Type == TypeRefs:
			b.WriteString(`(?:` + regexp.QuoteMeta(sl.Prefix) + `(Fixes #[1-9][0-9]*(?:\nFixes #[1-9][0-9]*)*))?`)
		case sl.Type == TypeBullets:
			b.WriteString(`((?s:.*?))`)
		case sl.Orig == "" && styled:
			b.WriteString(`(?:` + regexp.QuoteMeta(boldTail(sl.Prefix, true)) + `([^\n]*?))?`)
		case sl.Orig == "":
			b.WriteString(`(?:` + regexp.QuoteMeta(sl.Prefix) + `([^\n]*?))?`)
		case styled && sl.Block:
			b.WriteString(`((?: [^\n]*?)?(?:\n- [^\n]*)*)`)
		default:
			b.WriteString(`([^\n]*?)`)
		}
		last = loc[1]
	}
	b.WriteString(regexp.QuoteMeta(text[last:]))
	b.WriteString(`\z`)
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("prbody schema: the text does not compile to a parser: %w", err)
	}
	return re, nil
}

// Parse reads a body into slot values: strictly when it follows the schema
// text, else loosely by each slot's label, section and match.
func Parse(s *Schema, body string) Parsed {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	p := Parsed{Values: Values{}}
	if m := stampRE.FindStringSubmatch(body); m != nil {
		p.SchemaSHA, p.FormToken, p.Enroll = m[1], m[2], true
	}
	if enrollRE.MatchString(body) {
		p.Enroll = true
	}
	body = enrollRE.ReplaceAllString(stampRE.ReplaceAllString(body, ""), "")
	body = strings.TrimRight(body, " \t\n")
	if m := s.re.FindStringSubmatch(body); m != nil {
		p.Strict = true
		for i, key := range s.order {
			s.put(p.Values, key, m[i+1])
		}
		return p
	}
	styledLoose := false
	if nb := strings.TrimRight(footerRE.ReplaceAllString(body, ""), " \t\n"); nb != body {
		if m := s.reStyled.FindStringSubmatch(nb); m != nil {
			vals, ok := Values{}, true
			for i, key := range s.order {
				ok = ok && s.putStyled(vals, key, m[i+1])
			}
			if ok {
				p.Values, p.Strict, p.Styled = vals, true, true
				return p
			}
		}
		body = boldLabel.ReplaceAllString(nb, "$1:") // a styled body read loosely: its labels plain
		styledLoose = true
	}
	for _, key := range s.order {
		if styledLoose && s.Slots[key].Block {
			// a Block slot of a styled body edited out of its layout: its parts are not read line by line (#92g review 1)
			p.Ambiguous = append(p.Ambiguous, Ambiguity{Key: key, Why: "a readable body edited out of its layout: its parts are not guessed"})
			continue
		}
		raw, ok, why := s.find(body, key)
		if why != "" {
			p.Ambiguous = append(p.Ambiguous, Ambiguity{Key: key, Why: why})
			continue
		}
		if ok {
			s.put(p.Values, key, raw)
		}
	}
	return p
}

// put stores one captured slot text; the template's own text (an unfilled
// slot) is absent.
func (s *Schema) put(vals Values, key, raw string) {
	sl := s.Slots[key]
	switch sl.Type {
	case TypeRefs:
		if strings.TrimSpace(raw) == "" {
			return
		}
		if refs, ok := refsOf(raw); ok {
			vals[key] = refs
		} else {
			vals[key] = raw // not refs: Check refuses it by type
		}
	case TypeBox:
		vals[key] = raw == "x" || raw == "X"
	case TypeBullets:
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == strings.TrimSpace(sl.Orig) {
			return
		}
		var items []string
		for _, ln := range strings.Split(raw, "\n") {
			it, ok := strings.CutPrefix(ln, "- ")
			if !ok {
				vals[key] = raw // not a bullet list: Check refuses it by type
				return
			}
			items = append(items, it)
		}
		vals[key] = items
	default:
		if raw == "" || raw == sl.Orig {
			return
		}
		vals[key] = raw
	}
}

// find is the loose reader of one slot: its text, whether it was found, and
// why it is ambiguous ("" when it is not): a section heading, a label, a box
// line or an answer number found more than once is never guessed between.
func (s *Schema) find(body, key string) (string, bool, string) {
	sl := s.Slots[key]
	if sl.Type == TypeRefs {
		raw, ok := findRefs(body) // anywhere in the body: enrolling never drops a closing reference
		return raw, ok, ""
	}
	scope := body
	if sl.Section != "" {
		if n := headings(body, sl.Section); n > 1 {
			return "", false, fmt.Sprintf("section %q occurs %d times", sl.Section, n)
		}
		sec, ok := section(body, sl.Section)
		if !ok {
			return "", false, ""
		}
		scope = sec
	}
	switch {
	case sl.Type == TypeBox:
		var hits []string
		for _, ln := range strings.Split(scope, "\n") {
			t := strings.TrimSpace(ln)
			if strings.Contains(t, sl.Match) && len(t) >= 5 && (strings.HasPrefix(t, "- [") || strings.HasPrefix(t, "* [")) && t[4] == ']' {
				hits = append(hits, t[3:4])
			}
		}
		if len(hits) > 1 {
			return "", false, fmt.Sprintf("%d checkbox lines name %q", len(hits), sl.Match)
		}
		if len(hits) == 1 {
			return hits[0], true, ""
		}
		return "", false, ""
	case sl.Type == TypeBullets:
		var items []string
		for _, ln := range strings.Split(scope, "\n") {
			if it, ok := strings.CutPrefix(ln, "- "); ok {
				items = append(items, "- "+it)
			} else if len(items) > 0 && strings.HasPrefix(ln, "  ") && strings.TrimSpace(ln) != "" {
				return "", false, "a bullet list with nested or continued lines"
			} else if len(items) > 0 {
				break
			}
		}
		if len(items) == 0 {
			return "", false, ""
		}
		return strings.Join(items, "\n"), true, ""
	case sl.Num > 0:
		if n := numberCount(scope, sl.Num); n > 1 {
			return "", false, fmt.Sprintf("the number %d. occurs %d times", sl.Num, n)
		}
		a, ok := answer(scope, sl.Num)
		return a, ok, ""
	case sl.Label != "":
		var vals []string
		for _, ln := range strings.Split(scope, "\n") {
			_, rest, ok := strings.Cut(ln, sl.Label)
			if !ok {
				continue
			}
			vals = append(vals, strings.TrimSpace(trailingComment.ReplaceAllString(rest, "")))
		}
		if len(vals) > 1 {
			return "", false, fmt.Sprintf("the label %q occurs %d times", sl.Label, len(vals))
		}
		if len(vals) == 1 && vals[0] != "" {
			return vals[0], true, ""
		}
	}
	return "", false, ""
}

// headings counts the lines that open heading.
func headings(body, heading string) int {
	n := 0
	for _, ln := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), heading) {
			n++
		}
	}
	return n
}

// numberCount counts the numbered points n. in scope.
func numberCount(scope string, n int) int {
	c := 0
	for _, m := range numbered.FindAllStringSubmatch(scope, -1) {
		if m[1] == fmt.Sprint(n) {
			c++
		}
	}
	return c
}

var boldLabel = regexp.MustCompile(`\*\*([A-Z][A-Za-z0-9-]*(?: [A-Za-z0-9-]+){0,3}):\*\*`)

var trailingComment = regexp.MustCompile(`\s*<!--.*?-->\s*$`)

// section is the text after a heading line up to the next heading of the same
// or a higher level.
func section(body, heading string) (string, bool) {
	lines := strings.Split(body, "\n")
	level := len(heading) - len(strings.TrimLeft(heading, "#"))
	for i, ln := range lines {
		if !strings.HasPrefix(strings.TrimSpace(ln), heading) {
			continue
		}
		var out []string
		for _, l := range lines[i+1:] {
			t := strings.TrimSpace(l)
			if h := len(t) - len(strings.TrimLeft(t, "#")); h > 0 && h <= level && strings.HasPrefix(t[h:], " ") {
				break
			}
			out = append(out, l)
		}
		return strings.Join(out, "\n"), true
	}
	return "", false
}

var numbered = regexp.MustCompile(`(?:^|\s)([1-9])\.\s+`)

// answer is the Nth numbered answer: after the template's question
// "N. **...**", the "Answer:" text or the paragraph after it; after an inline
// "N. <answer>", the text up to "N+1.".
func answer(scope string, n int) (string, bool) {
	idx := numbered.FindAllStringSubmatchIndex(scope, -1)
	for i, loc := range idx {
		if scope[loc[2]:loc[3]] != fmt.Sprint(n) {
			continue
		}
		end := len(scope)
		for _, nx := range idx[i+1:] {
			if scope[nx[2]:nx[3]] == fmt.Sprint(n+1) {
				end = nx[0]
				break
			}
		}
		chunk := scope[loc[1]:end]
		if strings.HasPrefix(chunk, "**") {
			if _, a, ok := strings.Cut(chunk, "Answer:"); ok {
				chunk = a
			} else if parts := strings.SplitN(chunk, "\n\n", 2); len(parts) == 2 {
				chunk = strings.SplitN(parts[1], "\n\n", 2)[0]
			} else {
				return "", false
			}
		}
		a := strings.Join(strings.Fields(chunk), " ")
		if a == "" {
			return "", false
		}
		return a, true
	}
	return "", false
}
