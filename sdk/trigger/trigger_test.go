package trigger

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

const testOperator = "8:orgid:00000000-0000-0000-0000-0000000000c1"

func init() { SetOperator(testOperator, "") }

func mustParse(t *testing.T, s string) Rules {
	t.Helper()
	rs, err := Parse(json.RawMessage(s))
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return rs
}

// tierOf runs one event through rules: "wake", "record", "drop", or "keep:<tier>".
func tierOf(rs Rules, e model.Event) string {
	kept, dropped := rs.Apply([]model.Event{e}, nil)
	if len(dropped) == 1 {
		return "drop"
	}
	switch kept[0].Tier {
	case model.TierWake:
		return "wake"
	case model.TierRecord:
		return "record"
	}
	return "none"
}

var (
	owner   = model.Event{Kind: "teams_new", Author: "Ada Example", AuthorID: testOperator, Text: "owner note"}
	usera2  = model.Event{Kind: "teams_new", Author: "UserA2", AuthorID: "8:orgid:00000000-0000-0000-0000-00000000000a", Text: "Please LOOK at the build"}
	comment = model.Event{Kind: model.EvCommentNew, Author: "userq", Text: "first line\nsecond line says SHIP", Tier: model.TierRecord}
)

func TestFromMatchesNameIDGuidAndOperator(t *testing.T) {
	for _, from := range []string{"operator", "OPERATOR", "Ada Example", "ada example", testOperator,
		strings.ToUpper(testOperator), "00000000-0000-0000-0000-0000000000c1"} {
		rs := mustParse(t, `[{"from":`+string(mustJSON(from))+`,"action":"record"},{"default":true,"action":"wake"}]`)
		if got := tierOf(rs, owner); got != "record" {
			t.Errorf("from %q: owner -> %s; want record", from, got)
		}
		if got := tierOf(rs, usera2); got != "wake" {
			t.Errorf("from %q: control usera2 -> %s; want wake", from, got)
		}
	}
}

// With no operator configured the word matches nobody, not even a sender with no id, and a set that names him says so.
// RED if "operator" falls back to anyone.
func TestTheOperatorNotConfigured(t *testing.T) {
	SetOperator("", "how to configure one")
	defer SetOperator(testOperator, "")
	for _, e := range []model.Event{owner, usera2, {Author: "operator"}, {}} {
		if senderIs("operator", e) {
			t.Errorf("operator matched %+v", e)
		}
	}
	for _, s := range []string{`[{"from":" Operator ","action":"record"},{"default":true,"action":"wake"}]`,
		`[{"not_from":["a","operator"],"action":"drop"},{"default":true,"action":"wake"}]`} {
		if err := mustParse(t, s).CheckOperator(); !errors.Is(err, ErrNoOperator) || !strings.Contains(err.Error(), "how to configure one") {
			t.Errorf("%s: %v", s, err)
		}
	}
	if err := Teams().CheckOperator(); !errors.Is(err, ErrNoOperator) {
		t.Errorf("the default Teams set: %v", err)
	}
	if err := SourceDefault().CheckOperator(); err != nil {
		t.Errorf("control, a set that does not name him: %v", err)
	}
	SetOperator(testOperator, "")
	if err := Teams().CheckOperator(); err != nil {
		t.Errorf("control, configured: %v", err)
	}
}

func TestFromListAndNotFrom(t *testing.T) {
	rs := mustParse(t, `[{"from":["nobody","UserA2"],"action":"drop"},{"default":true,"action":"record"}]`)
	if tierOf(rs, usera2) != "drop" || tierOf(rs, owner) != "record" {
		t.Fatalf("from list: usera2 %s owner %s", tierOf(rs, usera2), tierOf(rs, owner))
	}
	rs = mustParse(t, `[{"not_from":"operator","action":"wake"},{"default":true,"action":"record"}]`)
	if tierOf(rs, usera2) != "wake" || tierOf(rs, owner) != "record" {
		t.Fatalf("not_from: usera2 %s owner %s", tierOf(rs, usera2), tierOf(rs, owner))
	}
}

func TestContainsIsCaseInsensitiveOverFullText(t *testing.T) {
	rs := mustParse(t, `[{"contains":["nothing","ship"],"action":"wake"},{"default":true,"action":"record"}]`)
	if got := tierOf(rs, comment); got != "wake" {
		t.Fatalf("contains on the SECOND line -> %s; want wake (full text, not the first line)", got)
	}
	if got := tierOf(rs, usera2); got != "record" {
		t.Fatalf("control: no word -> %s; want record", got)
	}
	// Detail stands in when a source gave no Text.
	if got := tierOf(rs, model.Event{Detail: "ship it"}); got != "wake" {
		t.Fatalf("Detail fallback -> %s", got)
	}
}

func TestRegexAndKind(t *testing.T) {
	rs := mustParse(t, `[{"regex":"(?i)\\blook\\b","kind":"teams_new","action":"wake"},{"default":true,"action":"drop"}]`)
	if got := tierOf(rs, usera2); got != "wake" {
		t.Fatalf("regex+kind -> %s", got)
	}
	other := usera2
	other.Kind = "teams_edited"
	if got := tierOf(rs, other); got != "drop" {
		t.Fatalf("kind must also match (AND): -> %s", got)
	}
	if got := tierOf(rs, owner); got != "drop" {
		t.Fatalf("control: regex miss -> %s", got)
	}
}

func TestFirstMatchWinsAndKeep(t *testing.T) {
	rs := mustParse(t, `[{"from":"userq","action":"keep"},{"contains":"ship","action":"wake"},{"default":true,"action":"drop"}]`)
	if got := tierOf(rs, comment); got != "record" {
		t.Fatalf("keep must leave the source tier (record) and stop there: -> %s", got)
	}
	rs = mustParse(t, `[{"default":true,"action":"keep"}]`)
	w := comment
	w.Tier = model.TierWake
	if tierOf(rs, comment) != "record" || tierOf(rs, w) != "wake" {
		t.Fatal("default keep changed a source tier")
	}
}

// The order ops set: a figaro-sent message (disclosure footer, under the owner's account) wakes even though
// from=operator would record it.
func TestTeamsDefaultsDisclosureBeatsOperator(t *testing.T) {
	rs := Teams()
	sent := owner
	sent.Text = "build is red\n\nAgent-Authored on behalf of Ada Example."
	if got := tierOf(rs, sent); got != "wake" {
		t.Fatalf("disclosed agent message -> %s; want wake", got)
	}
	sent.Text = "x\nSENT BY FIGARO, Ada Example's automation."
	if got := tierOf(rs, sent); got != "wake" {
		t.Fatalf("per-message disclosure -> %s; want wake", got)
	}
	if got := tierOf(rs, owner); got != "record" {
		t.Fatalf("owner -> %s; want record", got)
	}
	if got := tierOf(rs, usera2); got != "wake" {
		t.Fatalf("usera2 -> %s; want wake", got)
	}
	del := usera2
	del.Kind = "teams_deleted"
	if got := tierOf(rs, del); got != "record" {
		t.Fatalf("deletion -> %s; want record", got)
	}
	// What add-* writes round-trips through Parse.
	if _, err := Parse(rs.JSON()); err != nil {
		t.Fatalf("teams defaults do not parse: %v", err)
	}
	if _, err := Parse(SourceDefault().JSON()); err != nil {
		t.Fatalf("source default does not parse: %v", err)
	}
}

func TestParseRejects(t *testing.T) {
	for in, want := range map[string]string{
		``:                                    "empty",
		`[]`:                                  "empty rule set",
		`{"default":true}`:                    "not a rule list",
		`[{"from":"a","action":"wake"}]`:      "last rule must be",
		`[{"default":true}]`:                  "action is required",
		`[{"default":true,"action":"shout"}]`: "unknown action",
		`[{"action":"wake"},{"default":true,"action":"record"}]`:             "no match fields",
		`[{"default":true,"action":"wake"},{"from":"a","action":"record"}]`:  "must be last",
		`[{"default":true,"from":"a","action":"wake"}]`:                      "takes no match fields",
		`[{"regex":"(","action":"wake"},{"default":true,"action":"record"}]`: "regex",
		`[{"form":"a","action":"wake"},{"default":true,"action":"record"}]`:  "unknown field",
		`[{"from":7,"action":"wake"},{"default":true,"action":"record"}]`:    "string or a list",
	} {
		_, err := Parse(json.RawMessage(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%s) = %v; want an error containing %q", in, err, want)
		}
	}
	// Control: the same shapes, fixed, parse; and a value stored as a JSON string is unwrapped.
	mustParse(t, `[{"from":"a","action":"wake"},{"default":true,"action":"record"}]`)
	mustParse(t, string(mustJSON(`[{"default":true,"action":"wake"}]`)))
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestParseRefusesBlankNotFrom(t *testing.T) {
	for _, raw := range []string{
		`[{"not_from":"","action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"not_from":null,"action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"not_from":[""],"action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"not_from":["usera2"," "],"action":"drop"},{"default":true,"action":"wake"}]`,
	} {
		if _, err := Parse(json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "blank not_from") {
			t.Errorf("Parse(%s) = %v; want a blank not_from error", raw, err)
		}
	}
	rs := mustParse(t, `[{"not_from":"operator","action":"drop"},{"default":true,"action":"wake"}]`)
	if tierOf(rs, owner) != "wake" || tierOf(rs, usera2) != "drop" {
		t.Fatalf("not_from operator: owner %s usera2 %s", tierOf(rs, owner), tierOf(rs, usera2))
	}
}
