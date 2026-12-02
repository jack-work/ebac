// Package prbody renders a pull request body from a versioned template schema
// and parses a body back into the schema's slot values.
//
// The schema IS the template: its text is the template verbatim, with each
// fill-in point written as a marker, {{slot:<key>}} or {{box:<key>}}, and each
// slot remembering the template text it replaced (Slot.Orig). So
//   - the static prose, headings and order of a rendered body equal the
//     template's by construction (Render only substitutes markers);
//   - Load proves the schema is the template: putting every Orig back yields
//     text whose git blob sha is TemplateSHA (a schema cut from another
//     template, or edited outside the markers, does not load);
//   - Parse is the inverse of Render over the same text.
//
// Render never returns a partial body: every missing or invalid slot is a
// Refusal, and a body naming an internal term (sdk/disclose) is refused.
// Conditions (named path globs) are computed from the PR's changed paths and
// decide which sections are required; an N/A box bound to a condition is
// computed, never ticked by hand.
package prbody

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/gluck/ebac/sdk/disclose"
)

// Slot types.
const (
	TypeLine    = "line"    // one line of text
	TypeBullets = "bullets" // "- item" lines
	TypeBox     = "box"     // a checkbox: [ ] or [x]
)

// Writers: a slot written only by the evidence generator refuses a seat's write.
const WriterGenerator = "generator"

// Slot is one fill-in point of the template.
type Slot struct {
	Type string `json:"type"`
	// Orig is the template text the marker replaced (a guidance comment, or
	// "[ ]" for a box); "" for a slot the template has no text for (an answer
	// appended after a question), which then renders as nothing when absent.
	Orig string `json:"orig"`
	// Prefix is rendered before a present value of a slot whose Orig is "".
	Prefix string `json:"prefix,omitempty"`
	// Required: "" (optional), "always", "if:<cond>[&&<cond>...]",
	// "before_merge" (required for a merge only: evidence written after the
	// PR opens),
	// "before_merge_unless_none:<slot>" (required for a merge when <slot> is
	// not a "none - <why>" value).
	Required string `json:"required,omitempty"`
	// Rule names a value rule (rules below); "" accepts any non-comment text.
	Rule string `json:"rule,omitempty"`
	// Min and Max bound a bullets slot's item count (0 = no bound).
	Min int `json:"min,omitempty"`
	Max int `json:"max,omitempty"`
	// Box: "" (free), "computed_not:<cond>" (ticked iff the condition is
	// false; computed, a supplied contrary value is refused), "tick_if:<cond>"
	// (must be ticked when the condition holds), "tick" (must be ticked).
	Box string `json:"box,omitempty"`
	// Hint is the schema's wording of what the slot takes, appended to a
	// rule's refusal (the template's own words live in the schema, not here).
	Hint string `json:"hint,omitempty"`
	// Reason (box only) names a line slot (rule na_reason) whose
	// "n/a - <why>" answers a tick_if box left unticked: the item does not
	// apply, and the reason says why.
	Reason string `json:"reason,omitempty"`
	// Writer: "" (any) or "generator".
	Writer string `json:"writer,omitempty"`
	// NotAuthor: the value must differ from the PR author (a confirming owner).
	NotAuthor bool `json:"not_author,omitempty"`
	// Loose parse (an existing body that does not follow the template text):
	// Label finds a line slot ("Risk:"); Section scopes a bullets slot or a
	// box ("## Test plan"); Match finds a box's line in its section; Num finds
	// the Nth numbered answer in its section.
	Label   string `json:"label,omitempty"`
	Section string `json:"section,omitempty"`
	Match   string `json:"match,omitempty"`
	Num     int    `json:"num,omitempty"`
	// The readable render (style.go): Block lets a line slot hold a list of
	// parts; Split "before_after" lays a Risk-like line out as BEFORE/AFTER
	// bullets; Link "repo_path" renders a repo path as a link.
	Block bool   `json:"block,omitempty"`
	Split string `json:"split,omitempty"`
	Link  string `json:"link,omitempty"`
}

// Schema is one repo's template, versioned by the template's blob sha.
type Schema struct {
	Repo         string              `json:"repo"`
	TemplatePath string              `json:"template_path"`
	TemplateSHA  string              `json:"template_sha"`
	Text         string              `json:"text"`
	Conditions   map[string][]string `json:"conditions"`
	Slots        map[string]Slot     `json:"slots"`
	// Merge is the repo's merge rules (the github cache's merge_ready reads
	// them); opaque here.
	Merge json.RawMessage `json:"merge,omitempty"`
	// Style gates the readable render and names the footer's figaro version.
	Style *Style `json:"style,omitempty"`

	sha      string   // the schema's own identity: sha256 of the loaded bytes, 12 hex
	order    []string // slot keys in text order
	re       *regexp.Regexp
	styled   string         // the text with its labels bold (style.go)
	reStyled *regexp.Regexp // the parser of a styled body
}

// Values are slot values: string (line), []string (bullets), bool (box).
type Values map[string]any

// Input is one render.
type Input struct {
	Values       Values
	ChangedPaths []string
	Author       string // the PR author (NotAuthor slots)
	// MainTemplateSHA is the template blob at the base branch now ("" = not
	// checked). A different sha means the template moved: render refuses until
	// the schema is cut from it.
	MainTemplateSHA string
	ForMerge        bool   // enforce the before_merge rules
	FormID          string // "" = no stamp; else the stamp names it by StampToken(FormID)
	PR              int    // the PR number: the schema's Style names the PRs that render readably
}

// Refusal is one reason a body cannot be rendered.
type Refusal struct {
	Key  string `json:"key"`
	Rule string `json:"rule"`
}

func (r Refusal) String() string { return r.Key + ": " + r.Rule }

var marker = regexp.MustCompile(`\{\{(slot|box):([a-z0-9_.]+)\}\}`)

// Load parses and checks a schema: every marker has a slot of the matching
// type and every slot has exactly one marker; every named condition and rule
// exists; and the template rebuilt from the markers' Orig has the git blob sha
// TemplateSHA.
func Load(data []byte) (*Schema, error) {
	var s Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("prbody schema: %w", err)
	}
	sum := sha256.Sum256(data)
	s.sha = hex.EncodeToString(sum[:])[:12]
	seen := map[string]bool{}
	for _, m := range marker.FindAllStringSubmatch(s.Text, -1) {
		kind, key := m[1], m[2]
		sl, ok := s.Slots[key]
		if !ok {
			return nil, fmt.Errorf("prbody schema: marker %s has no slot", m[0])
		}
		if seen[key] {
			return nil, fmt.Errorf("prbody schema: slot %s has two markers", key)
		}
		seen[key] = true
		if (kind == "box") != (sl.Type == TypeBox) {
			return nil, fmt.Errorf("prbody schema: marker %s does not match slot type %q", m[0], sl.Type)
		}
		if sl.Type != TypeLine && sl.Type != TypeBullets && sl.Type != TypeBox && sl.Type != TypeRefs {
			return nil, fmt.Errorf("prbody schema: slot %s: unknown type %q", key, sl.Type)
		}
		if (sl.Block || sl.Split != "" || sl.Link != "") && sl.Type != TypeLine {
			return nil, fmt.Errorf("prbody schema: slot %s: block, split and link are for line slots", key)
		}
		if sl.Split != "" && (sl.Split != SplitBeforeAfter || !sl.Block) {
			return nil, fmt.Errorf("prbody schema: slot %s: split %q needs block and is %q only", key, sl.Split, SplitBeforeAfter)
		}
		if sl.Link != "" && sl.Link != LinkRepoPath {
			return nil, fmt.Errorf("prbody schema: slot %s: unknown link %q", key, sl.Link)
		}
		if sl.Rule != "" && rules[sl.Rule] == nil {
			return nil, fmt.Errorf("prbody schema: slot %s: unknown rule %q", key, sl.Rule)
		}
		for _, c := range append(condsOf(sl.Required), condsOf(sl.Box)...) {
			if _, ok := s.Conditions[c]; !ok {
				return nil, fmt.Errorf("prbody schema: slot %s: unknown condition %q", key, c)
			}
		}
		if sl.Reason != "" {
			if r, ok := s.Slots[sl.Reason]; !ok || r.Type != TypeLine || r.Rule != "na_reason" {
				return nil, fmt.Errorf("prbody schema: slot %s: reason %q is no line slot with rule na_reason", key, sl.Reason)
			}
		}
		if src, ok := strings.CutPrefix(sl.Required, "before_merge_unless_none:"); ok {
			if _, ok := s.Slots[src]; !ok {
				return nil, fmt.Errorf("prbody schema: slot %s: before_merge names no slot %q", key, src)
			}
		}
		s.order = append(s.order, key)
	}
	for key := range s.Slots {
		if !seen[key] {
			return nil, fmt.Errorf("prbody schema: slot %s has no marker in the text", key)
		}
	}
	if got := GitBlobSHA([]byte(s.Original())); got != s.TemplateSHA {
		return nil, fmt.Errorf("prbody schema: the text with every slot's orig put back has blob sha %s, not template_sha %s: the schema is not that template", got, s.TemplateSHA)
	}
	if s.Style != nil && (s.Style.All || len(s.Style.PRs) > 0) && s.Style.FigaroVersion == "" {
		return nil, fmt.Errorf("prbody schema: style names PRs but no figaro_version for the footer")
	}
	re, err := s.compile(s.Text, false)
	if err != nil {
		return nil, err
	}
	s.re = re
	s.styled = s.styleText()
	if s.reStyled, err = s.compile(s.styled, true); err != nil {
		return nil, err
	}
	return &s, nil
}

// SHA is the schema's identity (sha256 of the loaded bytes, 12 hex): the stamp carries it.
func (s *Schema) SHA() string { return s.sha }

// Original is the template the schema was cut from: the text with every marker
// replaced by the template text it stands for.
func (s *Schema) Original() string {
	return marker.ReplaceAllStringFunc(s.Text, func(m string) string {
		return s.Slots[marker.FindStringSubmatch(m)[2]].Orig
	})
}

// GitBlobSHA is git's object id of a blob with these bytes (git hash-object).
func GitBlobSHA(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// CheckWrite refuses a write of key by writer when the slot is the generator's.
func (s *Schema) CheckWrite(key, writer string) error {
	sl, ok := s.Slots[key]
	if !ok {
		return fmt.Errorf("prbody: %s is no slot of the %s schema", key, s.Repo)
	}
	if sl.Writer == WriterGenerator && writer != WriterGenerator {
		return fmt.Errorf("prbody: %s is written by the evidence generator only, not by %s", key, writer)
	}
	return nil
}

// Conditions evaluates every named condition over the changed paths.
func (s *Schema) Conds(paths []string) map[string]bool {
	out := map[string]bool{}
	for name, globs := range s.Conditions {
		for _, p := range paths {
			if anyGlob(globs, p) {
				out[name] = true
				break
			}
		}
		if !out[name] {
			out[name] = false
		}
	}
	return out
}

// Render returns the body, or every refusal (never a partial body).
func Render(s *Schema, in Input) (string, []Refusal) {
	vals, refs := s.Check(in)
	styled := s.Styled(in.PR)
	if styled && s.Style.FigaroVersion == "" {
		refs = append(refs, Refusal{"footer", "the schema names no figaro version for the footer"})
	}
	if len(refs) > 0 {
		return "", refs
	}
	text := s.Text
	if styled {
		text = s.styled
	}
	body := marker.ReplaceAllStringFunc(text, func(m string) string {
		key := marker.FindStringSubmatch(m)[2]
		if styled {
			return s.renderStyled(key, vals[key])
		}
		return s.renderSlot(key, vals[key])
	})
	if styled {
		body = strings.TrimRight(body, "\n") + "\n\n" + Footer(s.Style.FigaroVersion) + "\n"
	}
	if in.FormID != "" {
		body = strings.TrimRight(body, "\n") + "\n\n" + Stamp(s.sha, in.FormID) + "\n"
	}
	if why := disclose.Disclosure(body); why != "" {
		return "", []Refusal{{Key: "body", Rule: why}}
	}
	return body, nil
}

// Stamp is the enrollment stamp a rendered body carries. It names the form by
// StampToken, never by its id: a form id is internal and may not reach GitHub
// (the deployed disclosure rule refused every render that carried one, #92i).
func Stamp(schemaSHA, formID string) string {
	return "<!-- prbody:" + schemaSHA + ":" + StampToken(formID) + " -->"
}

// StampToken is the stamp's name for a form: the first 12 hex of sha256(id).
func StampToken(formID string) string {
	sum := sha256.Sum256([]byte(formID))
	return hex.EncodeToString(sum[:])[:12]
}

// Check validates the input against the schema: the values to render (N/A
// boxes computed) and every refusal, in text order.
func (s *Schema) Check(in Input) (Values, []Refusal) {
	var refs []Refusal
	refuse := func(k, r string) { refs = append(refs, Refusal{k, r}) }
	if in.MainTemplateSHA != "" && in.MainTemplateSHA != s.TemplateSHA {
		refuse("template", fmt.Sprintf("the template moved to %s; this schema is cut from %s: update the schema before rendering", in.MainTemplateSHA, s.TemplateSHA))
	}
	conds := s.Conds(in.ChangedPaths)
	vals := Values{}
	for _, key := range s.order {
		sl := s.Slots[key]
		v, present := in.Values[key]
		if sl.Type == TypeBox {
			want, computed := boxComputed(sl.Box, conds)
			got, isBool := v.(bool)
			switch {
			case present && !isBool:
				refuse(key, "a box is true or false")
				continue
			case computed && present && got != want:
				refuse(key, fmt.Sprintf("computed from the changed paths (%s): it must be %s", strings.TrimPrefix(sl.Box, "computed_not:"), tick(want)))
				continue
			case computed:
				got = want
			}
			if c, ok := strings.CutPrefix(sl.Box, "tick_if:"); ok && conds[c] && !got && !naGiven(sl, in.Values) {
				refuse(key, "must be ticked: the PR "+c)
			}
			if sl.Box == "tick" && !got {
				refuse(key, "must be ticked")
			}
			vals[key] = got
			continue
		}
		req := s.required(sl, conds, in)
		if !present || empty(v) {
			if req {
				refuse(key, "required"+reqWhy(sl.Required))
			}
			continue
		}
		switch sl.Type {
		case TypeLine:
			if items, isList := asItems(v); isList && sl.Block {
				if !s.Styled(in.PR) {
					refuse(key, "a list of parts renders only in the readable style")
					continue
				}
				bad := false
				for i, it := range items {
					if strings.TrimSpace(it) == "" || strings.ContainsAny(it, "\r\n") || isComment(it) {
						refuse(fmt.Sprintf("%s[%d]", key, i+1), "one non-empty line of text, not the template's comment")
						bad = true
					}
				}
				if bad {
					continue
				}
				if why := valueRule(sl, strings.Join(items, " "), in.Author); why != "" {
					refuse(key, why)
					continue
				}
				vals[key] = items
				continue
			}
			t, ok := v.(string)
			if !ok {
				refuse(key, "a line slot takes one line of text")
				continue
			}
			if strings.ContainsAny(t, "\r\n") {
				refuse(key, "one line only")
				continue
			}
			if why := valueRule(sl, t, in.Author); why != "" {
				refuse(key, why)
				continue
			}
			vals[key] = t
		case TypeRefs:
			refs, ok := asItems(v)
			if !ok {
				refuse(key, "a refs slot takes a list of issue references")
				continue
			}
			bad := false
			for i, r := range refs {
				if !refRE.MatchString(r) {
					refuse(fmt.Sprintf("%s[%d]", key, i+1), "an issue reference is #N")
					bad = true
				}
			}
			if !bad {
				vals[key] = refs
			}
		case TypeBullets:
			items, ok := asItems(v)
			if !ok {
				refuse(key, "a bullets slot takes a list of lines")
				continue
			}
			if sl.Min > 0 && len(items) < sl.Min || sl.Max > 0 && len(items) > sl.Max {
				refuse(key, fmt.Sprintf("%d item(s); %s", len(items), bound(sl.Min, sl.Max)))
				continue
			}
			bad := false
			for i, it := range items {
				if strings.TrimSpace(it) == "" || strings.ContainsAny(it, "\r\n") || isComment(it) {
					refuse(fmt.Sprintf("%s[%d]", key, i+1), "one non-empty line of text, not the template's comment")
					bad = true
				}
			}
			if !bad {
				vals[key] = items
			}
		}
	}
	var extra []string
	for k := range in.Values {
		if _, ok := s.Slots[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		refuse(k, "no slot of this schema")
	}
	return vals, refs
}

// naGiven: the box's reason slot holds a valid "n/a - <why>".
func naGiven(sl Slot, vals Values) bool {
	if sl.Reason == "" {
		return false
	}
	t, _ := vals[sl.Reason].(string)
	return naRE.MatchString(strings.TrimSpace(t))
}

func (s *Schema) required(sl Slot, conds map[string]bool, in Input) bool {
	switch r := sl.Required; {
	case r == "always":
		return true
	case strings.HasPrefix(r, "if:"):
		for _, c := range condsOf(r) {
			if !conds[c] {
				return false
			}
		}
		return true
	case r == "before_merge":
		return in.ForMerge
	case strings.HasPrefix(r, "before_merge_unless_none:"):
		src := strings.TrimPrefix(r, "before_merge_unless_none:")
		t, _ := in.Values[src].(string)
		return in.ForMerge && t != "" && !isNone(t)
	}
	return false
}

func reqWhy(r string) string {
	switch {
	case strings.HasPrefix(r, "if:"):
		return " (the PR " + strings.ReplaceAll(strings.TrimPrefix(r, "if:"), "&&", " and ") + ")"
	case r == "before_merge":
		return " before merge"
	case strings.HasPrefix(r, "before_merge_unless_none:"):
		return " before merge (" + strings.TrimPrefix(r, "before_merge_unless_none:") + " is not none)"
	}
	return ""
}

func (s *Schema) renderSlot(key string, v any) string {
	sl := s.Slots[key]
	switch sl.Type {
	case TypeBox:
		b, _ := v.(bool)
		return tick(b)
	case TypeRefs:
		refs, ok := v.([]string)
		if !ok || len(refs) == 0 {
			return sl.Orig
		}
		return sl.Prefix + refsText(refs)
	case TypeBullets:
		items, ok := v.([]string)
		if !ok || len(items) == 0 {
			return sl.Orig
		}
		return "- " + strings.Join(items, "\n- ")
	default:
		t, ok := v.(string)
		if !ok || t == "" {
			return sl.Orig
		}
		if sl.Orig == "" {
			return sl.Prefix + t
		}
		return t
	}
}

func tick(b bool) string {
	if b {
		return "[x]"
	}
	return "[ ]"
}

func boxComputed(rule string, conds map[string]bool) (want, computed bool) {
	if c, ok := strings.CutPrefix(rule, "computed_not:"); ok {
		return !conds[c], true
	}
	return false, false
}

func condsOf(rule string) []string {
	for _, p := range []string{"if:", "computed_not:", "tick_if:"} {
		if rest, ok := strings.CutPrefix(rule, p); ok {
			return strings.Split(rest, "&&")
		}
	}
	return nil
}

func bound(min, max int) string {
	switch {
	case min > 0 && max > 0:
		return fmt.Sprintf("%d to %d", min, max)
	case min > 0:
		return fmt.Sprintf("at least %d", min)
	}
	return fmt.Sprintf("at most %d", max)
}

func empty(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(t) == ""
	case []string:
		return len(t) == 0
	case []any:
		return len(t) == 0
	}
	return false
}

func asItems(v any) ([]string, bool) {
	switch t := v.(type) {
	case []string:
		return t, true
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// anyGlob: '**' spans directories, '*' stays inside one segment.
func anyGlob(globs []string, p string) bool {
	for _, g := range globs {
		if globRE(g).MatchString(p) {
			return true
		}
	}
	return false
}

func globRE(g string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case g[i] == '*':
			b.WriteString("[^/]*")
		case g[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// SortedRefusals orders refusals by key (a stable report).
func SortedRefusals(r []Refusal) []Refusal {
	out := append([]Refusal(nil), r...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
