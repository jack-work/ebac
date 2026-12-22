// Package trigger is the core's one decision about every event, from every
// source: does it wake the seat, is it only recorded, or is it dropped.
//
// Sources only translate an upstream into model.Events and give each one the
// tier their own knowledge suggests (a seat's own post, a resolved thread, a
// bot stamp). The rules then decide, the same way for every source. They live
// on the critic's ROLE FORM under key `trigger`, so whoever holds the role can
// change them with `figaro set`, and ebac reads them every round.
//
// The value is an ordered JSON list; the first rule that matches wins:
//
//	[{"contains": ["Agent-Authored on behalf of", "Sent by Figaro"], "action": "wake"},
//	 {"from": "operator", "action": "record"},
//	 {"default": true, "action": "wake"}]
//
// Match fields (all given fields must match; a list matches if any entry does):
//
//	from      the sender's display name, sender id or bare guid, case-insensitive;
//	          the word "operator" is the owner (SetOperator, his Teams sender id).
//	not_from  matches when the sender is NONE of these.
//	contains  case-insensitive substrings of the full message text.
//	regex     a Go regular expression over the full text (add (?i) for case).
//	kind      the event kind, e.g. teams_new, thread_new, comment_new, author_new.
//	stamp_role  the role in a figaro seat's keel stamp ("Figaro <aria8> (<role>)"); "*" = any figaro.
//	path      a glob over the event's path (keel: the file a thread is on);
//	          '*' is one segment, '**' any number of segments, anywhere.
//
// Actions: wake (worth a turn), record (inbox only, never wakes), drop
// (neither inbox nor wake), keep (leave the tier the source chose).
//
// Routing: a rule may add "to": "@role". The events it matches are delivered
// to that role instead of the critic's alert target, one wake per role; a
// rule can route without changing the tier ("action": "keep"). The default
// rule may route too. A dropped event cannot be routed.
//
// The last rule must be {"default": true, "action": ...} and carry no match
// fields. A rule set that does not parse is never applied: ebac keeps the last
// good set, writes the error to the form key trigger_error, and the round
// continues.
package trigger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jack-work/ebac/sdk/model"
)

var ErrNoOperator = errors.New("no operator_sender is configured and this critic's trigger rules name the operator, so its chat was not read and no rule acted")

type operatorID struct{ sender, help string }

var operator atomic.Pointer[operatorID]

func SetOperator(sender, help string) { operator.Store(&operatorID{sender, help}) }

func Operator() string {
	if o := operator.Load(); o != nil {
		return o.sender
	}
	return ""
}

func (rs Rules) CheckOperator() error {
	if Operator() != "" || !rs.nameOperator() {
		return nil
	}
	if o := operator.Load(); o != nil && o.help != "" {
		return fmt.Errorf("%w: %s", ErrNoOperator, o.help)
	}
	return ErrNoOperator
}

func (rs Rules) nameOperator() bool {
	for _, r := range rs {
		for _, n := range append(slices.Clone(r.From), r.NotFrom...) {
			if isOperator(n) {
				return true
			}
		}
	}
	return false
}

func isOperator(name string) bool { return strings.EqualFold(strings.TrimSpace(name), "operator") }

// FormKey is the role-form key the rules live in; ErrorKey says why the
// current value is not in force.
const (
	FormKey  = "trigger"
	ErrorKey = "trigger_error"
)

type Action string

const (
	Wake   Action = "wake"
	Record Action = "record"
	Drop   Action = "drop"
	Keep   Action = "keep"
)

// Disclosures are the footers figaro-sent Teams messages carry. Those messages
// go out under the owner's account, so they must be matched BEFORE
// `from: operator`, or every agent alert in an owner DM would be muted.
var Disclosures = []string{"Agent-Authored on behalf of", "Sent by Figaro"}

// list is a JSON string or a list of strings.
type list []string

func (l *list) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*l = list{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("want a string or a list of strings, got %s", b)
	}
	*l = many
	return nil
}

type Rule struct {
	From     list   `json:"from,omitempty"`
	NotFrom  list   `json:"not_from,omitempty"`
	Contains list   `json:"contains,omitempty"`
	Regex    string `json:"regex,omitempty"`
	Kind     list   `json:"kind,omitempty"`
	Path     list   `json:"path,omitempty"`
	// StampRole matches a comment stamped by a figaro seat of one of these
	// roles: keel's write endpoint writes "jack via Figaro <aria8> (<role>)" and
	// names the author "Figaro <aria8> (<role>) ⟩ <account>". "*" matches
	// any figaro-stamped author (any role), and never anyone else.
	StampRole list `json:"stamp_role,omitempty"`
	// RoleInPath matches an event whose path names a role: a directory
	// segment, or the file name without ".md", equal to a role name the
	// caller knows; the event is routed to that role (the deepest segment
	// wins). It takes no "to".
	RoleInPath bool   `json:"role_in_path,omitempty"`
	Default    bool   `json:"default,omitempty"`
	Action     Action `json:"action"`
	// To routes the event to this role (@form) instead of the critic's
	// alert target; empty keeps the critic's own.
	To string `json:"to,omitempty"`

	re *regexp.Regexp
}

type Rules []Rule

func (r Rule) hasMatch() bool {
	return len(r.From) > 0 || len(r.NotFrom) > 0 || len(r.Contains) > 0 || r.Regex != "" || len(r.Kind) > 0 ||
		len(r.Path) > 0 || r.RoleInPath || len(r.StampRole) > 0
}

// Parse validates a rule set. A value stored as a JSON string holding the list
// (a hand-typed `figaro set`) is accepted too.
func Parse(raw json.RawMessage) (Rules, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("empty rule set")
	}
	if raw[0] == '"' {
		var inner string
		if err := json.Unmarshal(raw, &inner); err != nil {
			return nil, err
		}
		raw = json.RawMessage(inner)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var rs Rules
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("not a rule list: %w", err)
	}
	if len(rs) == 0 {
		return nil, fmt.Errorf("empty rule set: a final {\"default\": true, \"action\": ...} is required")
	}
	for i := range rs {
		r := &rs[i]
		at := fmt.Sprintf("rule %d", i+1)
		switch r.Action {
		case Wake, Record, Drop, Keep:
		case "":
			return nil, fmt.Errorf("%s: action is required (wake|record|drop|keep)", at)
		default:
			return nil, fmt.Errorf("%s: unknown action %q (wake|record|drop|keep)", at, r.Action)
		}
		if r.To != "" && (!strings.HasPrefix(r.To, "@") || len(r.To) < 2 || strings.ContainsAny(r.To, " \t\n")) {
			return nil, fmt.Errorf("%s: to %q: want a role form (@id)", at, r.To)
		}
		if r.RoleInPath && r.To != "" {
			return nil, fmt.Errorf("%s: role_in_path routes to the role it finds: drop the to", at)
		}
		if (r.To != "" || r.RoleInPath) && r.Action == Drop {
			return nil, fmt.Errorf("%s: to with action drop: a dropped event goes nowhere", at)
		}
		for _, n := range r.NotFrom {
			if strings.TrimSpace(n) == "" {
				return nil, fmt.Errorf("%s: a blank not_from matches every sender: name one or drop the field", at)
			}
		}
		for _, g := range r.Path {
			if err := CheckGlob(g); err != nil {
				return nil, fmt.Errorf("%s: path %q: %w", at, g, err)
			}
		}
		if r.Default {
			if r.hasMatch() {
				return nil, fmt.Errorf("%s: a default rule takes no match fields", at)
			}
			if i != len(rs)-1 {
				return nil, fmt.Errorf("%s: the default rule must be last (rules after it never run)", at)
			}
			continue
		}
		if !r.hasMatch() {
			return nil, fmt.Errorf("%s: no match fields; it would match everything: mark it {\"default\": true}", at)
		}
		if r.Regex != "" {
			re, err := regexp.Compile(r.Regex)
			if err != nil {
				return nil, fmt.Errorf("%s: regex: %w", at, err)
			}
			r.re = re
		}
	}
	if !rs[len(rs)-1].Default {
		return nil, fmt.Errorf("the last rule must be {\"default\": true, \"action\": ...}")
	}
	return rs, nil
}

// matches reports whether r matches e and, for role_in_path, the role found.
func (r Rule) matches(e model.Event, roles map[string]string) (bool, string) {
	if !r.matchFields(e) {
		return false, ""
	}
	if !r.RoleInPath {
		return true, r.To
	}
	role := RoleInPath(e.Path, roles)
	return role != "", role
}

// RoleInPath is the role a path names: the deepest directory segment, or the
// file name without ".md", that is a key of roles. "" when none is.
func RoleInPath(p string, roles map[string]string) string {
	if p == "" || len(roles) == 0 {
		return ""
	}
	segs := strings.Split(p, "/")
	segs[len(segs)-1] = strings.TrimSuffix(segs[len(segs)-1], ".md")
	for i := len(segs) - 1; i >= 0; i-- {
		if id, ok := roles[segs[i]]; ok && id != "" {
			return id
		}
	}
	return ""
}

var stampRole = regexp.MustCompile(`^Figaro [0-9a-f]{8,32} \(([a-z0-9-]{1,40})\)$`)

// StampRole is the role in a figaro-stamped keel author ("Figaro <aria8>
// (<role>) ⟩ <account>", or the alias alone); "" for anyone else.
func StampRole(author string) string {
	alias, _, _ := strings.Cut(author, " ⟩ ")
	if m := stampRole.FindStringSubmatch(strings.TrimSpace(alias)); m != nil {
		return m[1]
	}
	return ""
}

// NeedsRoles says a rule uses role_in_path, so the caller must pass the
// role names it knows to Apply.
func (rs Rules) NeedsRoles() bool {
	for _, r := range rs {
		if r.RoleInPath {
			return true
		}
	}
	return false
}

func (r Rule) matchFields(e model.Event) bool {
	if len(r.From) > 0 && !anySender(r.From, e) {
		return false
	}
	if len(r.NotFrom) > 0 && anySender(r.NotFrom, e) {
		return false
	}
	text := e.Text
	if text == "" {
		text = e.Detail
	}
	if len(r.Contains) > 0 {
		low, hit := strings.ToLower(text), false
		for _, c := range r.Contains {
			if c != "" && strings.Contains(low, strings.ToLower(c)) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if r.re != nil && !r.re.MatchString(text) {
		return false
	}
	if len(r.StampRole) > 0 {
		role, hit := StampRole(e.Author), false
		for _, want := range r.StampRole {
			if role != "" && (want == "*" || role == want) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(r.Path) > 0 {
		hit := false
		for _, g := range r.Path {
			if Glob(g, e.Path) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(r.Kind) > 0 {
		hit := false
		for _, k := range r.Kind {
			if strings.EqualFold(k, string(e.Kind)) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

func bareGUID(id string) string { return strings.TrimPrefix(strings.ToLower(id), "8:orgid:") }

func anySender(names list, e model.Event) bool {
	for _, n := range names {
		if senderIs(n, e) {
			return true
		}
	}
	return false
}

func senderIs(name string, e model.Event) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if isOperator(name) {
		if name = Operator(); name == "" {
			return false
		}
	}
	id := strings.ToLower(e.AuthorID)
	low := strings.ToLower(name)
	if strings.EqualFold(e.Author, name) {
		return true
	}
	return id != "" && (low == id || bareGUID(low) == bareGUID(id))
}

// Apply runs the rules over events: the first matching rule decides each one,
// its tier and its route. roles maps role names to role forms for
// role_in_path (nil when no rule uses it). It returns the events that survive
// (with their tier and route set) and those dropped.
func (rs Rules) Apply(events []model.Event, roles map[string]string) (kept, dropped []model.Event) {
	for _, e := range events {
		act := Keep
		for _, r := range rs {
			if r.Default {
				act, e.Route = r.Action, r.To
				break
			}
			if ok, to := r.matches(e, roles); ok {
				act, e.Route = r.Action, to
				break
			}
		}
		switch act {
		case Wake:
			e.Tier = model.TierWake
		case Record:
			e.Tier = model.TierRecord
		case Drop:
			dropped = append(dropped, e)
			continue
		}
		kept = append(kept, e)
	}
	return kept, dropped
}

// Teams is the default set for a Teams chat: a deletion is recorded; a
// figaro-sent message (it carries a disclosure footer, under the owner's
// account) wakes; the owner himself is recorded; everyone else wakes.
func Teams() Rules {
	return Rules{
		{Kind: list{"teams_deleted"}, Action: Record},
		{Contains: list(Disclosures), Action: Wake},
		{From: list{"operator"}, Action: Record},
		{Default: true, Action: Wake},
	}
}

// SourceDefault leaves every event at the tier its source chose.
func SourceDefault() Rules { return Rules{{Default: true, Action: Keep}} }

// DefaultFor is the set `ebac add-*` writes, and the set in force on a role
// form with no trigger key.
func DefaultFor(source string) Rules {
	if source == "teams-chat" {
		return Teams()
	}
	if source == "github-releases" {
		return Rules{{Default: true, Action: Wake}} // every release wakes (W7 item 3)
	}
	if source == "band-hub" {
		return Rules{{Default: true, Action: Drop}} // a mirror: studiers see the form, nobody is woken
	}
	return SourceDefault()
}

// JSON is the rule set as it is written to the form.
func (rs Rules) JSON() json.RawMessage {
	b, _ := json.Marshal(rs)
	return b
}
