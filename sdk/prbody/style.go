package prbody

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The readable render (#92g, the owner's approved sample 12-02): the same
// values, laid out for a reader, inside the same template. Deterministic, and
// Parse reads it back (a styled body parses strictly to the values rendered):
//   - a line slot's label in the template ("Risk:") renders bold ("**Risk:**");
//     so does a prefix slot's label ("Confirmed by:");
//   - a Block line slot takes one line or a list of parts: one line renders
//     after its label, a list as "- " bullets under it;
//   - a Block slot with Split "before_after" whose one line reads
//     "<head> BEFORE: <b> AFTER: <a>" renders its head, then BEFORE and AFTER
//     as two bullets;
//   - a bullet that opens with a short label ("Arm tests: ...") renders the
//     label bold;
//   - a Link "repo_path" slot naming a repo path renders it as a link;
//   - the body ends with the footer (#92f), the schema's figaro version.
// Only the PRs Style names render it (Style.All: every PR); any other renders
// exactly as before.

// Style is the schema's readable-render gate and footer version.
type Style struct {
	PRs           []int  `json:"prs,omitempty"`
	All           bool   `json:"all,omitempty"`
	FigaroVersion string `json:"figaro_version,omitempty"`
	OnBehalfOf    string `json:"on_behalf_of,omitempty"`
}

// Split and link kinds.
const (
	SplitBeforeAfter = "before_after"
	LinkRepoPath     = "repo_path"
)

// Styled: PR n renders the readable layout.
func (s *Schema) Styled(n int) bool {
	if s.Style == nil {
		return false
	}
	return s.Style.All || n > 0 && slices.Contains(s.Style.PRs, n)
}

var (
	labelTail = regexp.MustCompile(`(^|[\s(])([A-Z][A-Za-z-]*(?: [a-z][A-Za-z-]*){0,3}):([ \t]*)$`)
	partRE    = regexp.MustCompile(`^([A-Z][A-Za-z0-9-]*(?: [A-Za-z0-9-]+){0,3}):( |$)`)
	unpartRE  = regexp.MustCompile(`^\*\*([A-Z][A-Za-z0-9-]*(?: [A-Za-z0-9-]+){0,3}):\*\*( |$)`)
	pathOnly  = regexp.MustCompile(`^([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+\.[A-Za-z0-9]+)(\s.*)?$`)
	linkRE    = regexp.MustCompile("^\\[`([^`]+)`\\]\\(\\.\\./([^)]+)\\)(.*)$")
	footerRE  = regexp.MustCompile(`(?m)\n*^---\n<sub>Agent-authored (?:on behalf of [^\n<>]+ )?by \[figaro\]\(https://github\.com/jack-work/figaro\) [^\n]*</sub>[ \t]*$\n?`)
)

const footerURL = "https://github.com/jack-work/figaro"

// Footer is the body's last line pair (#92f): one, never appended twice.
func Footer(version, onBehalfOf string) string {
	by := "Agent-authored by"
	if onBehalfOf != "" {
		by = "Agent-authored on behalf of " + onBehalfOf + " by"
	}
	return "---\n<sub>" + by + " [figaro](" + footerURL + ") " + version + ".</sub>"
}

func checkOnBehalfOf(v string) error {
	if v != strings.TrimSpace(v) || strings.ContainsAny(v, "<>") || strings.ContainsFunc(v, unicode.IsControl) {
		return errors.New("prbody schema: style on_behalf_of must be one trimmed line with no control characters, < or >")
	}
	return nil
}

// boldTail bolds the label ending t ("... Risk: " -> "... **Risk:** "); keep
// false drops the space after it (a Block slot renders its own).
func boldTail(t string, keep bool) string {
	m := labelTail.FindStringSubmatchIndex(t)
	if m == nil {
		return t
	}
	sp := t[m[6]:m[7]]
	if !keep {
		sp = ""
	}
	return t[:m[4]] + "**" + t[m[4]:m[5]] + ":**" + sp
}

// styleText is the schema text with every line slot's label bold.
func (s *Schema) styleText() string {
	var b strings.Builder
	last := 0
	for _, loc := range marker.FindAllStringSubmatchIndex(s.Text, -1) {
		seg := s.Text[last:loc[0]]
		if sl := s.Slots[s.Text[loc[4]:loc[5]]]; sl.Type == TypeLine && sl.Orig != "" {
			nl := strings.LastIndex(seg, "\n") + 1
			seg = seg[:nl] + boldTail(seg[nl:], !sl.Block)
		}
		b.WriteString(seg)
		b.WriteString(s.Text[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(s.Text[last:])
	return b.String()
}

func partLabel(it string) string {
	if strings.HasPrefix(it, "*") {
		return it
	}
	if m := partRE.FindStringSubmatchIndex(it); m != nil {
		return "**" + it[m[2]:m[3]] + ":**" + it[m[3]+1:]
	}
	return it
}

func unpartLabel(it string) string {
	if m := unpartRE.FindStringSubmatchIndex(it); m != nil {
		return it[m[2]:m[3]] + ":" + it[m[3]+3:]
	}
	return it
}

// splitBA cuts "<head> BEFORE: <b> AFTER: <a>" (each once, in that order).
func splitBA(t string) (head, before, after string, ok bool) {
	if strings.Count(t, " BEFORE: ") != 1 || strings.Count(t, " AFTER: ") != 1 {
		return "", "", "", false
	}
	i := strings.Index(t, " BEFORE: ")
	j := strings.Index(t, " AFTER: ")
	if i <= 0 || j < i+len(" BEFORE: ")+1 || j+len(" AFTER: ") >= len(t) {
		return "", "", "", false
	}
	return t[:i], t[i+1 : j], t[j+1:], true
}

// renderStyled is one slot's readable text.
func (s *Schema) renderStyled(key string, v any) string {
	sl := s.Slots[key]
	switch sl.Type {
	case TypeBox:
		b, _ := v.(bool)
		return tick(b)
	case TypeRefs:
		return s.renderSlot(key, v)
	case TypeBullets:
		items, ok := v.([]string)
		if !ok || len(items) == 0 {
			return sl.Orig
		}
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = partLabel(it)
		}
		return "- " + strings.Join(out, "\n- ")
	}
	if items, ok := v.([]string); ok && sl.Block {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = partLabel(it)
		}
		return "\n- " + strings.Join(out, "\n- ")
	}
	t, _ := v.(string)
	if t == "" {
		if sl.Block && sl.Orig != "" {
			return " " + sl.Orig
		}
		return sl.Orig
	}
	if sl.Orig == "" {
		return boldTail(sl.Prefix, true) + t
	}
	if sl.Link == LinkRepoPath {
		if m := pathOnly.FindStringSubmatch(t); m != nil {
			t = "[`" + m[1] + "`](../" + m[1] + ")" + m[2]
		}
	}
	if sl.Block {
		if sl.Split == SplitBeforeAfter {
			if h, b, a, ok := splitBA(t); ok {
				return " " + h + "\n- " + partLabel(b) + "\n- " + partLabel(a)
			}
		}
		return " " + t
	}
	return t
}

// putStyled stores one slot captured from a styled body; false: the text is
// no styled render of any value (the body is not read strictly).
func (s *Schema) putStyled(vals Values, key, raw string) bool {
	sl := s.Slots[key]
	switch {
	case sl.Type == TypeBullets:
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == strings.TrimSpace(sl.Orig) {
			return true
		}
		var items []string
		for _, ln := range strings.Split(raw, "\n") {
			it, ok := strings.CutPrefix(ln, "- ")
			if !ok {
				return false
			}
			items = append(items, unpartLabel(it))
		}
		vals[key] = items
		return true
	case sl.Type != TypeLine:
		s.put(vals, key, raw)
		return true
	case sl.Block:
		head, rest, multi := strings.Cut(raw, "\n")
		if head != "" {
			h, ok := strings.CutPrefix(head, " ")
			if !ok {
				return false
			}
			head = h
		}
		if !multi {
			if head == "" || head == sl.Orig {
				return true
			}
			vals[key] = s.unlink(sl, head)
			return true
		}
		var items []string
		for _, ln := range strings.Split(rest, "\n") {
			it, ok := strings.CutPrefix(ln, "- ")
			if !ok {
				return false
			}
			items = append(items, unpartLabel(it))
		}
		if head == "" {
			vals[key] = items
			return true
		}
		if sl.Split == SplitBeforeAfter && len(items) == 2 && strings.HasPrefix(items[0], "BEFORE: ") && strings.HasPrefix(items[1], "AFTER: ") {
			vals[key] = head + " " + items[0] + " " + items[1]
			return true
		}
		return false
	default:
		if raw == "" || raw == sl.Orig {
			return true
		}
		vals[key] = s.unlink(sl, raw)
		return true
	}
}

func (s *Schema) unlink(sl Slot, t string) string {
	if sl.Link != LinkRepoPath {
		return t
	}
	if m := linkRE.FindStringSubmatch(t); m != nil && m[1] == m[2] {
		return m[1] + m[3]
	}
	return t
}
