package prbody

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// test-data: testdata/template.md testdata/schema.json

func load(t *testing.T) *Schema {
	t.Helper()
	b, err := os.ReadFile("testdata/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load(b)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s
}

// A PR touching src/ and a test: every section applies.
func full() Values {
	return Values{
		"summary.bullets":   []string{"the cache drops ended entries", "the bound alarms"},
		"observed":          "observed - the form grew to 212 KB in the 13:16 round",
		"contract":          "none - the cache's own state",
		"user_facing":       "none - an internal cache",
		"risk":              "cache size: BEFORE ended entries kept 24 h -> AFTER they leave at the round",
		"test_plan.items":   []string{"red first at abc1234", "green at def5678"},
		"proof_of_build":    "run 1234567 at abc1234: succeeded",
		"docs.box":          true,
		"docs.record":       "docs/design/cache.md",
		"code.exact":        true,
		"code.mechanism":    true,
		"code.mutant":       "M1 drop the bound: TestTheBoundAlarms died",
		"gate.q1":           "yes - more rows",
		"gate.q2":           "nothing",
		"risk.confirmed_by": "owner-b",
	}
}

var codeAndTest = []string{"src/cache.go", "src/cache_test.go"}

const fullBody = "# Demo PR template\n\n## Summary\n\n- the cache drops ended entries\n- the bound alarms\n\n" +
	"Observed: observed - the form grew to 212 KB in the 13:16 round\nContract: none - the cache's own state\n" +
	"User-facing: none - an internal cache\n\n## Risk\n\n" +
	"Risk: cache size: BEFORE ended entries kept 24 h -> AFTER they leave at the round\nConfirmed by: owner-b\n\n" +
	"## Test plan\n\n- red first at abc1234\n- green at def5678\n\n## Proof of build\n\n" +
	"Proof of build: run 1234567 at abc1234: succeeded\n\n## Docs\n\n" +
	"- [x] One record holds the prose. Record: docs/design/cache.md\n\n## Code tier\n\n" +
	"- [ ] N/A — this PR does not touch `src/`\n- [x] **Exact values** asserted\n" +
	"- [x] **Mechanism** tested by a mutant.\n  Mutant: M1 drop the bound: TestTheBoundAlarms died\n\n" +
	"## Gate questions\n\n1. **Is the new state stronger?** must be yes\n   Answer: yes - more rows\n" +
	"2. **What does the old state catch that the new does not?** must be \"nothing\"\n   Answer: nothing\n"

func TestGitBlobSHAIsGitsObjectID(t *testing.T) {
	if got := GitBlobSHA([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Fatalf("got %s", got)
	}
}

func TestTheSchemaIsTheTemplate(t *testing.T) {
	s := load(t)
	tmpl, _ := os.ReadFile("testdata/template.md")
	if s.Original() != string(tmpl) {
		t.Fatal("Original() is not the template")
	}
	if s.TemplateSHA != "201ec2b43697814bc9a46ad0a1c9076ce4b34585" {
		t.Fatalf("template_sha %s", s.TemplateSHA)
	}
}

func TestLoadRefusesASchemaThatIsNotItsTemplate(t *testing.T) {
	b, _ := os.ReadFile("testdata/schema.json")
	good := string(b)
	for _, c := range []struct{ name, from, to, want string }{
		{"static text edited", "# Demo PR template", "# Demo PR Template", "has blob sha"},
		{"a slot's orig edited", `"orig": "<!-- the checks that ran -->"`, `"orig": "<!-- the checks that were run -->"`, "has blob sha"},
		{"a slot with two markers", "Contract: {{slot:contract}}", "Contract: {{slot:contract}}{{slot:contract}}", "slot contract has two markers"},
		{"unknown type", `"type": "bullets"`, `"type": "list"`, `unknown type "list"`},
		{"marker without a slot", "{{slot:observed}}", "{{slot:observedx}}", "marker {{slot:observedx}} has no slot"},
		{"box marker on a line slot", "{{slot:observed}}", "{{box:observed}}", "does not match slot type"},
		{"unknown rule", `"rule": "observed"`, `"rule": "observedx"`, `unknown rule "observedx"`},
		{"unknown condition", `"computed_not:touches_code"`, `"computed_not:touches_nothing"`, `unknown condition "touches_nothing"`},
		{"before_merge names no slot", `before_merge_unless_none:risk"`, `before_merge_unless_none:riskx"`, `before_merge names no slot "riskx"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(good, c.from) {
				t.Fatalf("fixture lacks %q", c.from)
			}
			_, err := Load([]byte(strings.Replace(good, c.from, c.to, 1)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}

func TestASlotWithoutAMarkerDoesNotLoad(t *testing.T) {
	b, _ := os.ReadFile("testdata/schema.json")
	bad := strings.Replace(string(b), `"slots": {`, `"slots": {"extra": {"type": "line", "orig": ""},`, 1)
	if _, err := Load([]byte(bad)); err == nil || !strings.Contains(err.Error(), "slot extra has no marker") {
		t.Fatalf("got %v", err)
	}
}

func TestAFullFormRendersTheTemplateWithItsValues(t *testing.T) {
	s := load(t)
	body, refs := Render(s, Input{Values: full(), ChangedPaths: codeAndTest, Author: "author-a"})
	if refs != nil {
		t.Fatalf("refused: %v", refs)
	}
	if body != fullBody {
		t.Fatalf("body:\n%s\nwant:\n%s", body, fullBody)
	}
}

func TestARenderedBodyParsesBackToTheSameForm(t *testing.T) {
	s := load(t)
	body, refs := Render(s, Input{Values: full(), ChangedPaths: codeAndTest, Author: "author-a"})
	if refs != nil {
		t.Fatalf("refused: %v", refs)
	}
	p := Parse(s, body)
	want := full()
	want["code.na"] = false
	if !p.Strict || !reflect.DeepEqual(p.Values, want) {
		t.Fatalf("strict %v values %#v", p.Strict, p.Values)
	}
}

// A docs-only PR: the code N/A box is computed ticked, the code items and the
// gate answers are not asked for and render as the template's text.
func TestADocsOnlyPRRendersTheCodeSectionNA(t *testing.T) {
	s := load(t)
	v := full()
	for _, k := range []string{"code.exact", "code.mechanism", "code.mutant", "gate.q1", "gate.q2"} {
		delete(v, k)
	}
	body, refs := Render(s, Input{Values: v, ChangedPaths: []string{"docs/a.md"}})
	if refs != nil {
		t.Fatalf("refused: %v", refs)
	}
	want := "## Code tier\n\n- [x] N/A — this PR does not touch `src/`\n- [ ] **Exact values** asserted\n" +
		"- [ ] **Mechanism** tested by a mutant.\n\n## Gate questions\n\n1. **Is the new state stronger?** must be yes\n" +
		"2. **What does the old state catch that the new does not?** must be \"nothing\"\n"
	if !strings.HasSuffix(body, want) {
		t.Fatalf("body tail:\n%s", body[strings.Index(body, "## Code tier"):])
	}
	p := Parse(s, body)
	if !p.Strict || p.Values["code.na"] != true {
		t.Fatalf("parse: strict %v code.na %v", p.Strict, p.Values["code.na"])
	}
}

func refusals(t *testing.T, s *Schema, in Input) []Refusal {
	t.Helper()
	body, refs := Render(s, in)
	if refs == nil {
		t.Fatalf("rendered, want a refusal:\n%s", body)
	}
	if body != "" {
		t.Fatal("a refused render returned a body")
	}
	return refs
}

func with(v Values, k string, x any) Values {
	v[k] = x
	return v
}

func without(v Values, ks ...string) Values {
	for _, k := range ks {
		delete(v, k)
	}
	return v
}

// Each red row refuses exactly the slot and rule it names.
func TestEachInvalidSlotIsRefusedByName(t *testing.T) {
	s := load(t)
	for _, c := range []struct {
		name string
		in   Input
		key  string
		rule string
	}{
		{"risk missing", Input{Values: without(full(), "risk"), ChangedPaths: codeAndTest}, "risk", "required"},
		{"observed left as the template's comment", Input{Values: with(full(), "observed", `<!-- what was seen, and where -->`), ChangedPaths: codeAndTest},
			"observed", "still the template's comment"},
		{"observed without its kind", Input{Values: with(full(), "observed", "the form grew"), ChangedPaths: codeAndTest},
			"observed", "not an observed, or inferred (mitigation only), statement"},
		{"inferred without mitigation only", Input{Values: with(full(), "observed", "inferred - the cause"), ChangedPaths: codeAndTest},
			"observed", "not an observed, or inferred (mitigation only), statement"},
		{"risk without BEFORE -> AFTER", Input{Values: with(full(), "risk", "cache size: smaller now"), ChangedPaths: codeAndTest},
			"risk", "neither none with its reason nor an area with BEFORE and AFTER"},
		{"risk none without a reason", Input{Values: with(full(), "risk", "none"), ChangedPaths: codeAndTest},
			"risk", "none without its reason"},
		{"contract none without a reason", Input{Values: with(full(), "contract", "none"), ChangedPaths: codeAndTest},
			"contract", "none without its reason"},
		{"user-facing neither none nor possible", Input{Values: with(full(), "user_facing", "maybe"), ChangedPaths: codeAndTest},
			"user_facing", "neither none nor possible, with its reason: none or possible, then its reason"},
		{"code N/A ticked on a PR touching src/", Input{Values: with(full(), "code.na", true), ChangedPaths: codeAndTest},
			"code.na", "computed from the changed paths (touches_code): it must be [ ]"},
		{"code N/A unticked on a docs-only PR", Input{Values: with(without(full(), "gate.q1", "gate.q2"), "code.na", false), ChangedPaths: []string{"docs/a.md"}},
			"code.na", "computed from the changed paths (touches_code): it must be [x]"},
		{"a code item unticked on a PR touching src/", Input{Values: with(full(), "code.exact", false), ChangedPaths: codeAndTest},
			"code.exact", "must be ticked: the PR touches_code"},
		{"q1 not yes", Input{Values: with(full(), "gate.q1", "no"), ChangedPaths: codeAndTest},
			"gate.q1", `not "yes"`},
		{"q2 not nothing", Input{Values: with(full(), "gate.q2", "the old bound"), ChangedPaths: codeAndTest},
			"gate.q2", `not "nothing"`},
		{"q2 missing when the PR touches code and a test", Input{Values: without(full(), "gate.q2"), ChangedPaths: codeAndTest},
			"gate.q2", "required (the PR touches_gate and touches_code)"},
		{"three summary bullets where at most two", Input{Values: with(full(), "summary.bullets", []string{"a", "b", "c"}), ChangedPaths: codeAndTest},
			"summary.bullets", "3 item(s); 1 to 2"},
		{"no test plan", Input{Values: with(full(), "test_plan.items", []string{}), ChangedPaths: codeAndTest}, "test_plan.items", "required"},
		{"a line slot with two lines", Input{Values: with(full(), "contract", "a\nb"), ChangedPaths: codeAndTest}, "contract", "one line only"},
		{"proof of build without the commit", Input{Values: with(full(), "proof_of_build", "run 1234567 succeeded"), ChangedPaths: codeAndTest},
			"proof_of_build", "no run and commit, and not none (no pipeline)"},
		{"proof of build without the run", Input{Values: with(full(), "proof_of_build", "green at abc1234"), ChangedPaths: codeAndTest},
			"proof_of_build", "no run and commit, and not none (no pipeline)"},
		{"docs box unticked", Input{Values: with(full(), "docs.box", false), ChangedPaths: codeAndTest}, "docs.box", "must be ticked"},
		{"docs record neither a path nor none needed", Input{Values: with(full(), "docs.record", "the PR"), ChangedPaths: codeAndTest},
			"docs.record", "neither a path nor none needed"},
		{"the template moved", Input{Values: full(), ChangedPaths: codeAndTest, MainTemplateSHA: "1111111111111111111111111111111111111111"},
			"template", "the template moved to 1111111111111111111111111111111111111111; this schema is cut from 201ec2b43697814bc9a46ad0a1c9076ce4b34585: update the schema before rendering"},
		{"confirmed by the author, for merge", Input{Values: with(full(), "risk.confirmed_by", "author-a"), ChangedPaths: codeAndTest, Author: "author-a", ForMerge: true},
			"risk.confirmed_by", "must not be the PR author"},
		{"no confirmation of a risky change, for merge", Input{Values: without(full(), "risk.confirmed_by"), ChangedPaths: codeAndTest, ForMerge: true},
			"risk.confirmed_by", "required before merge (risk is not none)"},
		{"a box given a string", Input{Values: with(full(), "docs.box", "yes"), ChangedPaths: codeAndTest}, "docs.box", "a box is true or false"},
		{"a bullet left as the comment", Input{Values: with(full(), "summary.bullets", []string{"<!-- one or two lines -->"}), ChangedPaths: codeAndTest},
			"summary.bullets[1]", "one non-empty line of text, not the template's comment"},
		{"a PR number is no run", Input{Values: with(full(), "proof_of_build", "PR 999999 at abc1234"), ChangedPaths: codeAndTest},
			"proof_of_build", "no run and commit, and not none (no pipeline)"},
		{"a line slot given a list", Input{Values: with(full(), "contract", []string{"a"}), ChangedPaths: codeAndTest},
			"contract", "a line slot takes one line of text"},
		{"a bullets slot given a line", Input{Values: with(full(), "test_plan.items", "ran it"), ChangedPaths: codeAndTest},
			"test_plan.items", "a bullets slot takes a list of lines"},
		{"a confirming owner that is no login", Input{Values: with(full(), "risk.confirmed_by", "the owner"), ChangedPaths: codeAndTest, ForMerge: true},
			"risk.confirmed_by", "not a login"},
		{"a value for no slot", Input{Values: with(full(), "code.mutnt", "M1"), ChangedPaths: codeAndTest},
			"code.mutnt", "no slot of this schema"},
		{"n/a without its reason", Input{Values: with(full(), "code.mechanism_na", "n/a"), ChangedPaths: codeAndTest},
			"code.mechanism_na", "not n/a with its reason"},
		{"a none reason that is empty", Input{Values: with(full(), "contract", "none - "), ChangedPaths: codeAndTest},
			"contract", "none without its reason"},
		{"a body naming an internal term", Input{Values: with(full(), "contract", "the widgetbox thread"), ChangedPaths: codeAndTest},
			"body", `body names an internal term "widgetbox" (rule \bwidgetbox\b): GHE text may name figaro and nothing else internal; rephrase in broadly known terms`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := refusals(t, s, c.in)
			want := []Refusal{{c.key, c.rule}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v\nwant %v", got, want)
			}
		})
	}
}

// The other arms of the conditional rules: not asked for, not refused.
func TestConditionalSlotsAreNotAskedForWhenTheyDoNotApply(t *testing.T) {
	s := load(t)
	for _, c := range []struct {
		name string
		in   Input
	}{
		{"no confirmation needed for a draft", Input{Values: without(full(), "risk.confirmed_by"), ChangedPaths: codeAndTest}},
		{"no confirmation needed when risk is none", Input{Values: with(without(full(), "risk.confirmed_by"), "risk", "none - internal"), ChangedPaths: codeAndTest, ForMerge: true}},
		{"no gate answers when the PR touches code but no test", Input{Values: without(full(), "gate.q1", "gate.q2"), ChangedPaths: []string{"src/cache.go"}}},
		{"inferred with mitigation only", Input{Values: with(full(), "observed", "inferred - mitigation only - the follow-up #12"), ChangedPaths: codeAndTest}},
		{"possible user-facing", Input{Values: with(full(), "user_facing", "possible - a new field"), ChangedPaths: codeAndTest}},
		{"no pipeline queues the paths", Input{Values: with(full(), "proof_of_build", "none - no pipeline queues docs/**"), ChangedPaths: codeAndTest}},
		{"none needed", Input{Values: with(full(), "docs.record", "none needed (a test-only change)"), ChangedPaths: codeAndTest}},
		{"an item that does not apply, with its reason", Input{Values: with(with(full(), "code.mechanism", false), "code.mechanism_na", "n/a - no mechanism added"), ChangedPaths: codeAndTest}},
		{"a contract that starts with the word none", Input{Values: with(full(), "contract", "nonetheless the API doc v2"), ChangedPaths: codeAndTest}},
		{"the template has not moved", Input{Values: full(), ChangedPaths: codeAndTest, MainTemplateSHA: "201ec2b43697814bc9a46ad0a1c9076ce4b34585"}},
		{"a confirming owner other than the author", Input{Values: full(), ChangedPaths: codeAndTest, Author: "author-a", ForMerge: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, refs := Render(s, c.in); refs != nil {
				t.Fatalf("refused: %v", refs)
			}
		})
	}
}

// Every refusal at once: never a partial body.
func TestAllRefusalsAreListedTogether(t *testing.T) {
	s := load(t)
	got := refusals(t, s, Input{Values: Values{"code.na": true}, ChangedPaths: codeAndTest})
	want := []Refusal{
		{"summary.bullets", "required"}, {"observed", "required"}, {"contract", "required"}, {"user_facing", "required"},
		{"risk", "required"}, {"test_plan.items", "required"}, {"proof_of_build", "required"},
		{"docs.box", "must be ticked"}, {"docs.record", "required"},
		{"code.na", "computed from the changed paths (touches_code): it must be [ ]"},
		{"code.exact", "must be ticked: the PR touches_code"}, {"code.mechanism", "must be ticked: the PR touches_code"},
		{"gate.q1", "required (the PR touches_gate and touches_code)"}, {"gate.q2", "required (the PR touches_gate and touches_code)"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestOnlyTheGeneratorWritesEvidenceSlots(t *testing.T) {
	s := load(t)
	for _, c := range []struct {
		key, writer, want string
	}{
		{"proof_of_build", "seat", "prbody: proof_of_build is written by the evidence generator only, not by seat"},
		{"code.mutant", "seat", "prbody: code.mutant is written by the evidence generator only, not by seat"},
		{"proof_of_build", "generator", ""},
		{"risk", "seat", ""},
		{"nope", "seat", "prbody: nope is no slot of the demo/repo schema"},
	} {
		err := s.CheckWrite(c.key, c.writer)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("CheckWrite(%s, %s) = %q, want %q", c.key, c.writer, got, c.want)
		}
	}
}

// The bare template (every slot still its guidance comment) holds no values.
func TestTheBareTemplateParsesToNoValues(t *testing.T) {
	s := load(t)
	tmpl, _ := os.ReadFile("testdata/template.md")
	p := Parse(s, string(tmpl))
	want := Values{"docs.box": false, "code.na": false, "code.exact": false, "code.mechanism": false}
	if !p.Strict || !reflect.DeepEqual(p.Values, want) {
		t.Fatalf("strict %v values %#v", p.Strict, p.Values)
	}
}

func TestTheStampEnrollsAndNamesTheForm(t *testing.T) {
	s := load(t)
	body, refs := Render(s, Input{Values: full(), ChangedPaths: codeAndTest, FormID: "@form1"})
	if refs != nil {
		t.Fatalf("refused: %v", refs)
	}
	stamp := "<!-- prbody:" + s.SHA() + ":43e73a55e06e -->" // sha256("@form1")[:12]: the stamp names the form by token, never by id (#92i)
	if !strings.HasSuffix(body, "\n\n"+stamp+"\n") || len(s.SHA()) != 12 {
		t.Fatalf("tail %q", body[len(body)-80:])
	}
	p := Parse(s, strings.ReplaceAll(body, "\n", "\r\n"))
	if !p.Strict || !p.Enroll || p.SchemaSHA != s.SHA() || p.FormToken != "43e73a55e06e" {
		t.Fatalf("parsed %+v", p)
	}
	q := Parse(s, fullBody)
	if q.Enroll || q.FormToken != "" {
		t.Fatalf("an unstamped body enrolled: %+v", q)
	}
	r := Parse(s, fullBody+"\n<!-- prbody:enroll -->\n")
	if !r.Enroll || !r.Strict {
		t.Fatalf("the enroll line: %+v", r)
	}
}

// #92i: a render for a form id of the live shape passes the deployment's
// disclosure list (EBAC_DISCLOSE_NAMES; its rules "@[0-9a-f]{8,32}\b" and
// "\b[0-9a-f]{32}\b" are not in the embedded list, so they are named here):
// the stamp carries a token, never the id (every render of a live form id was
// refused by its own stamp).
func TestARenderForALiveFormIDPassesTheDeployedDisclosureRules(t *testing.T) {
	s := load(t)
	id := "@" + strings.Repeat("ab", 16) // a form id's shape (32 hex), built so this file names none
	body, refs := Render(s, Input{Values: full(), ChangedPaths: codeAndTest, FormID: id})
	if refs != nil {
		t.Fatalf("refused: %v", refs)
	}
	for _, rule := range []string{`@[0-9a-f]{8,32}\b`, `\b[0-9a-f]{32}\b`} {
		if m := regexp.MustCompile(rule).FindString(body); m != "" {
			t.Fatalf("the body names %q (deployed rule %s)", m, rule)
		}
	}
	if !strings.HasSuffix(body, "\n\n<!-- prbody:"+s.SHA()+":e59aab564722 -->\n") {
		t.Fatalf("tail %q", body[len(body)-60:])
	}
}

// #92i: a stamp that holds a raw form id is no stamp (the one format is the
// token; nothing was enrolled with the old one).
func TestAStampHoldingARawFormIDIsNotTrusted(t *testing.T) {
	s := load(t)
	raw := strings.Repeat("ab", 16)
	for _, tok := range []string{"@" + raw, raw, "@form1", "E59AAB564722", "e59aab56472"} {
		p := Parse(s, fullBody+"\n<!-- prbody:"+s.SHA()+":"+tok+" -->\n")
		if p.Enroll || p.FormToken != "" {
			t.Fatalf("stamp token %q trusted: %+v", tok, p)
		}
	}
}

// An existing body that does not follow the template text (a person wrote
// it): each slot is found by its label, section, match or number.
func TestALooseBodyIsReadByLabelsAndSections(t *testing.T) {
	s := load(t)
	body := "Fixes #12\n\n## Summary\n\nSome prose first.\n\n- one\n- two\n\nObserved: observed - in the log at 13:16\n" +
		"Contract: none - internal\nUser-facing: none - internal <!-- left over -->\n\n## Risk\n\nRisk: none - internal\n\n" +
		"## Test plan\n\n- [x] ran it\n\n## Docs\n\n- [x] One record holds the prose. Record: none needed\n\n## Code tier\n\n" +
		"- [x] N/A — this PR does not touch `src/`\n\n## Gate questions\n\n1. Yes: more rows. 2. Nothing.\n"
	p := Parse(s, body)
	want := Values{
		"summary.bullets": []string{"one", "two"}, "observed": "observed - in the log at 13:16", "contract": "none - internal",
		"user_facing": "none - internal", "risk": "none - internal", "test_plan.items": []string{"[x] ran it"},
		"docs.box": true, "docs.record": "none needed", "code.na": true, "gate.q1": "Yes: more rows.", "gate.q2": "Nothing.",
	}
	if p.Strict || !reflect.DeepEqual(p.Values, want) {
		t.Fatalf("strict %v\ngot  %#v\nwant %#v", p.Strict, p.Values, want)
	}
}

// The template's own numbered questions, each answered in the paragraph after it.
func TestALooseAnswerIsTheParagraphAfterItsQuestion(t *testing.T) {
	s := load(t)
	body := "## Gate questions\n\n1. **Is the new state stronger?** must be yes\n\nYes, two more rows.\n\n" +
		"2. **What does the old state catch that the new does not?** must be \"nothing\"\n\nNothing.\n"
	p := Parse(s, body)
	if p.Values["gate.q1"] != "Yes, two more rows." || p.Values["gate.q2"] != "Nothing." {
		t.Fatalf("got %#v", p.Values)
	}
}

func TestConditionsAreComputedFromPathGlobs(t *testing.T) {
	s := load(t)
	for _, c := range []struct {
		paths []string
		want  map[string]bool
	}{
		{[]string{"src/a/b.go"}, map[string]bool{"touches_code": true, "touches_gate": false}},
		{[]string{"srcx/a.go"}, map[string]bool{"touches_code": false, "touches_gate": false}},
		{[]string{"lib/tests/x.py"}, map[string]bool{"touches_code": false, "touches_gate": true}},
		{[]string{"tests/x.py"}, map[string]bool{"touches_code": false, "touches_gate": true}},
		{[]string{"lib/x_test.go"}, map[string]bool{"touches_code": false, "touches_gate": true}},
		{nil, map[string]bool{"touches_code": false, "touches_gate": false}},
	} {
		if got := s.Conds(c.paths); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %v want %v", c.paths, got, c.want)
		}
	}
}

// An n/a reason renders under its item and parses back.
func TestAnNAReasonRendersUnderItsItem(t *testing.T) {
	s := load(t)
	v := with(with(full(), "code.mechanism", false), "code.mechanism_na", "n/a - no mechanism added")
	body, refs := Render(s, Input{Values: v, ChangedPaths: codeAndTest})
	if refs != nil {
		t.Fatalf("refused: %v", refs)
	}
	want := "- [ ] **Mechanism** tested by a mutant.\n  Mutant: M1 drop the bound: TestTheBoundAlarms died\n  n/a - no mechanism added\n\n## Gate"
	if !strings.Contains(body, want) {
		t.Fatalf("body:\n%s", body)
	}
	p := Parse(s, body)
	if !p.Strict || p.Values["code.mechanism_na"] != "n/a - no mechanism added" || p.Values["code.mechanism"] != false {
		t.Fatalf("parse: %#v", p.Values)
	}
}

// A loose read never guesses between two places that name the same slot.
func TestALooseReadLeavesAnAmbiguousSlotEmpty(t *testing.T) {
	s := load(t)
	for _, c := range []struct {
		name, body, key, why string
	}{
		{"a label twice", "Contract: the API doc\nContract: none - internal\n", "contract", `the label "Contract:" occurs 2 times`},
		{"a section twice", "## Risk\n\nRisk: none - a\n\n## Risk\n\nRisk: none - b\n", "risk", `section "## Risk" occurs 2 times`},
		{"an answer number twice", "## Gate questions\n\n1. Yes, as of phase 1. of the plan. 2. Nothing.\n", "gate.q1", "the number 1. occurs 2 times"},
		{"two checkbox lines", "## Docs\n\n- [x] One record holds the prose.\n- [ ] One record holds the prose. (old)\n", "docs.box", `2 checkbox lines name "One record holds the prose."`},
		{"a nested bullet", "## Test plan\n\n- ran it\n  - on two nodes\n- read it back\n", "test_plan.items", "a bullet list with nested or continued lines"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := Parse(s, c.body)
			if _, set := p.Values[c.key]; set {
				t.Fatalf("%s was set: %#v", c.key, p.Values[c.key])
			}
			want := []Ambiguity{{Key: c.key, Why: c.why}}
			var got []Ambiguity
			for _, a := range p.Ambiguous {
				if a.Key == c.key {
					got = append(got, a)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v want %v", p.Ambiguous, want)
			}
		})
	}
}

// Evidence written after the PR opens is required before merge only: a draft renders its comment.
func TestABeforeMergeSlotIsAskedForAtMergeOnly(t *testing.T) {
	b, _ := os.ReadFile("testdata/schema.json")
	raw := strings.Replace(string(b), `"required": "always",
   "rule": "proof_of_build"`, `"required": "before_merge",
   "rule": "proof_of_build"`, 1)
	if raw == string(b) {
		t.Fatal("fixture: the proof slot's required line not found")
	}
	s, err := Load([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	v := without(full(), "proof_of_build")
	body, refs := Render(s, Input{Values: v, ChangedPaths: codeAndTest})
	if refs != nil || !strings.Contains(body, "Proof of build: <!-- the job and its commit -->\n") {
		t.Fatalf("draft: refs %v", refs)
	}
	got := refusals(t, s, Input{Values: v, ChangedPaths: codeAndTest, ForMerge: true})
	if !reflect.DeepEqual(got, []Refusal{{"proof_of_build", "required before merge"}}) {
		t.Fatalf("merge: %v", got)
	}
}
