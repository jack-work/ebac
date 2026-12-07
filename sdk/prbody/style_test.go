package prbody

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// test-data: testdata/schema-style.json (testdata/schema.json + block/split/link + style {prs [7], figaro 0.100.0, on behalf of Ada Example})

func loadStyle(t *testing.T) *Schema {
	t.Helper()
	b, err := os.ReadFile("testdata/schema-style.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Load(b)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s
}

func renderPR(t *testing.T, s *Schema, v Values, pr int) string {
	t.Helper()
	body, refs := Render(s, Input{Values: v, ChangedPaths: codeAndTest, PR: pr})
	if refs != nil {
		t.Fatalf("Render refused: %v", refs)
	}
	return body
}

func roundTrip(t *testing.T, s *Schema, body string, want Values) {
	t.Helper()
	p := Parse(s, body)
	if !p.Strict || !p.Styled {
		t.Fatalf("a styled body must read back strictly and styled: strict=%v styled=%v\n%s", p.Strict, p.Styled, body)
	}
	want = norm(want)
	if _, ok := want["code.na"]; !ok {
		want["code.na"] = false // a box always reads back
	}
	if !reflect.DeepEqual(norm(p.Values), want) {
		t.Fatalf("round trip:\n got %#v\nwant %#v", p.Values, want)
	}
	again, refs := Render(s, Input{Values: p.Values, ChangedPaths: codeAndTest, PR: 7})
	if refs != nil || again != body {
		t.Fatalf("Render(Parse(body)) != body (refs %v):\n%s\n---\n%s", refs, again, body)
	}
}

// norm compares []any from JSON-ish values and []string alike.
func norm(v Values) Values {
	out := Values{}
	for k, x := range v {
		if items, ok := asItems(x); ok {
			out[k] = items
		} else {
			out[k] = x
		}
	}
	return out
}

func TestAStyledPRRendersBoldLabelsALinkAndTheFooter(t *testing.T) {
	s := loadStyle(t)
	body := renderPR(t, s, full(), 7)
	for _, want := range []string{
		"**Observed:** observed - the form grew to 212 KB in the 13:16 round\n**Contract:** none - the cache's own state\n**User-facing:** none - an internal cache\n",
		"**Risk:** cache size: BEFORE ended entries kept 24 h -> AFTER they leave at the round\n**Confirmed by:** owner-b\n",
		"**Proof of build:** run 1234567 at abc1234: succeeded\n",
		"One record holds the prose. **Record:** [`docs/design/cache.md`](../docs/design/cache.md)\n",
		"\n  **Mutant:** M1 drop the bound: TestTheBoundAlarms died\n",
		"\n\n---\n<sub>Agent-authored on behalf of Ada Example by [figaro](https://github.com/jack-work/figaro) 0.100.0.</sub>\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("styled body lacks %q:\n%s", want, body)
		}
	}
	if !strings.HasSuffix(body, "0.100.0.</sub>\n") {
		t.Errorf("the footer must end the body:\n%s", body)
	}
	roundTrip(t, s, body, full())
}

func TestAPROutsideTheStyleRendersExactlyAsBefore(t *testing.T) {
	plain, styled := load(t), loadStyle(t)
	a, _ := Render(plain, Input{Values: full(), ChangedPaths: codeAndTest})
	b := renderPR(t, styled, full(), 8)
	if a != b || b != fullBody {
		t.Fatalf("a PR the style does not name must render byte-equal to today's:\n%s\n---\n%s", a, b)
	}
}

func TestARiskWithBeforeAndAfterRendersTwoBullets(t *testing.T) {
	s := loadStyle(t)
	v := full()
	v["risk"] = "cache size. BEFORE: ended entries kept 24 h. AFTER: they leave at the round."
	body := renderPR(t, s, v, 7)
	want := "**Risk:** cache size.\n- **BEFORE:** ended entries kept 24 h.\n- **AFTER:** they leave at the round.\n**Confirmed by:** owner-b\n"
	if !strings.Contains(body, want) {
		t.Fatalf("lacks %q:\n%s", want, body)
	}
	roundTrip(t, s, body, v)
}

func TestABlockListRendersBulletsUnderItsLabel(t *testing.T) {
	s := loadStyle(t)
	v := full()
	v["observed"] = []string{"observed - the form grew to 212 KB", "Red first: the new test failed at abc1234"}
	v["test_plan.items"] = []string{"Arm tests: red first at abc1234", "green at def5678"}
	body := renderPR(t, s, v, 7)
	for _, want := range []string{
		"**Observed:**\n- observed - the form grew to 212 KB\n- **Red first:** the new test failed at abc1234\n**Contract:**",
		"## Test plan\n\n- **Arm tests:** red first at abc1234\n- green at def5678\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lacks %q:\n%s", want, body)
		}
	}
	roundTrip(t, s, body, v)
}

func TestAListOfPartsIsRefusedOutsideTheStyle(t *testing.T) {
	s := loadStyle(t)
	v := full()
	v["observed"] = []string{"observed - a", "b"}
	if _, refs := Render(s, Input{Values: v, ChangedPaths: codeAndTest, PR: 8}); len(refs) != 1 || refs[0].Key != "observed" {
		t.Fatalf("want one observed refusal, got %v", refs)
	}
	v["observed"] = []string{"the form grew", "b"}
	if _, refs := Render(s, Input{Values: v, ChangedPaths: codeAndTest, PR: 7}); len(refs) != 1 || refs[0].Key != "observed" {
		t.Fatalf("a list keeps its rule (observed first): want one refusal, got %v", refs)
	}
}

func TestAStyledRenderWithoutAFigaroVersionIsRefused(t *testing.T) {
	s := loadStyle(t)
	s.Style.FigaroVersion = ""
	if _, refs := Render(s, Input{Values: full(), ChangedPaths: codeAndTest, PR: 7}); len(refs) != 1 || refs[0].Key != "footer" {
		t.Fatalf("want the footer refusal, got %v", refs)
	}
}

func TestStyleFieldsAreForLineSlotsAndSplitNeedsBlock(t *testing.T) {
	b, _ := os.ReadFile("testdata/schema-style.json")
	for _, bad := range []struct{ from, to string }{
		{`"block": true,
      "label": "Risk:"`, `"label": "Risk:"`},
		{`"link": "repo_path"`, `"link": "url"`},
	} {
		if !strings.Contains(string(b), bad.from) {
			t.Fatalf("fixture lacks %q", bad.from)
		}
		if _, err := Load([]byte(strings.Replace(string(b), bad.from, bad.to, 1))); err == nil {
			t.Errorf("Load must refuse %q -> %q", bad.from, bad.to)
		}
	}
}

// #92g review 1: a styled body edited out of its layout (a line added) is not read strictly; its Block slots are
// Ambiguous (left empty with why), never read line by line, so no part is silently dropped.
func TestAStyledBodyEditedOutOfItsLayoutLeavesItsBlockSlotsAmbiguous(t *testing.T) {
	s := loadStyle(t)
	v := full()
	v["observed"] = []string{"observed - the form grew to 212 KB", "Red first: the new test failed at abc1234"}
	v["risk"] = "cache size. BEFORE: ended entries kept 24 h. AFTER: they leave at the round."
	body := strings.Replace(renderPR(t, s, v, 7), "## Risk\n", "## Risk\n\nAn added line.\n", 1)
	p := Parse(s, body)
	if p.Strict {
		t.Fatal("an edited body must not read strictly")
	}
	amb := map[string]bool{}
	for _, a := range p.Ambiguous {
		amb[a.Key] = true
	}
	for _, k := range []string{"observed", "contract", "user_facing", "risk", "proof_of_build"} {
		if !amb[k] {
			t.Errorf("%s must be Ambiguous, got values %#v ambiguous %v", k, p.Values[k], p.Ambiguous)
		}
		if _, ok := p.Values[k]; ok {
			t.Errorf("%s must not be read loosely: %#v", k, p.Values[k])
		}
	}
	if items, _ := asItems(p.Values["test_plan.items"]); len(items) != 2 {
		t.Errorf("a non-Block slot is still read loosely: %#v", p.Values["test_plan.items"])
	}
}

// #92g review 4: a style naming PRs with no footer version does not load (once, fail closed), not refused every round.
func TestAStyleWithoutAFigaroVersionDoesNotLoad(t *testing.T) {
	b, _ := os.ReadFile("testdata/schema-style.json")
	bad := strings.Replace(string(b), `"figaro_version": "0.100.0"`, `"figaro_version": ""`, 1)
	if bad == string(b) {
		t.Fatal("fixture lacks the figaro_version")
	}
	if _, err := Load([]byte(bad)); err == nil || !strings.Contains(err.Error(), "figaro_version") {
		t.Fatalf("want a Load refusal naming figaro_version, got %v", err)
	}
}

// #92k: closing references render as "Fixes #N" lines in Summary and read back, plain and styled.
func TestClosingRefsRenderAsFixesLinesAndReadBack(t *testing.T) {
	s := loadStyle(t)
	v := full()
	v["links.fixes"] = []string{"#1", "#22"}
	plain := renderPR(t, s, v, 8)
	if !strings.Contains(plain, "- the bound alarms\n\nFixes #1\nFixes #22\n\nObserved:") {
		t.Fatalf("plain body lacks the Fixes lines:\n%s", plain)
	}
	p := Parse(s, plain)
	if !p.Strict || !reflect.DeepEqual(norm(p.Values)["links.fixes"], []string{"#1", "#22"}) {
		t.Fatalf("plain read back: strict %v refs %#v", p.Strict, p.Values["links.fixes"])
	}
	styled := renderPR(t, s, v, 7)
	if !strings.Contains(styled, "\n\nFixes #1\nFixes #22\n\n") {
		t.Fatalf("styled body lacks the Fixes lines:\n%s", styled)
	}
	roundTrip(t, s, styled, v)
}

// #92k: a loose read (enrolling a body off the template) keeps every closing line, wherever it sits.
func TestALooseReadKeepsEveryClosingRef(t *testing.T) {
	s := loadStyle(t)
	p := Parse(s, "Fixes #9001\n\n## Summary\n\nSome prose.\n\n- a change\n\ncloses #5\nFixes #9001\n")
	if p.Strict || !reflect.DeepEqual(norm(p.Values)["links.fixes"], []string{"#9001", "#5"}) {
		t.Fatalf("strict %v refs %#v", p.Strict, p.Values["links.fixes"])
	}
}

// #92k: a reference that is not #N is refused by name.
func TestARefThatIsNotAnIssueNumberIsRefused(t *testing.T) {
	s := loadStyle(t)
	v := full()
	v["links.fixes"] = []string{"9001"}
	if _, refs := Render(s, Input{Values: v, ChangedPaths: codeAndTest, PR: 8}); len(refs) != 1 || refs[0].Key != "links.fixes[1]" {
		t.Fatalf("want one links.fixes[1] refusal, got %v", refs)
	}
}

// #92k review N1/N2: the loose read takes every closing keyword GitHub reads, mid-sentence and in lists, and none
// inside fenced code.
func TestALooseReadTakesEveryClosingKeywordOutsideCode(t *testing.T) {
	s := loadStyle(t)
	body := "## Summary\n\nThis PR fixes #5. Also Fixes: #6, closed #7\n- Resolves #8\n\n```\nFixes #99\n```\n~~~text\ncloses #98\n~~~\n"
	p := Parse(s, body)
	if got := norm(p.Values)["links.fixes"]; !reflect.DeepEqual(got, []string{"#5", "#6", "#7", "#8"}) {
		t.Fatalf("refs %#v", got)
	}
}

// The footer names the trusted style.on_behalf_of, else no one, and reads back either way. RED if the footer ignores
// on_behalf_of or an unset one still renders an "on behalf of" clause.
func TestTheFooterNamesTheTrustedPrincipalElseNoOne(t *testing.T) {
	b, err := os.ReadFile("testdata/schema-style.json")
	if err != nil {
		t.Fatal(err)
	}
	unset := strings.Replace(string(b), `"on_behalf_of": "Ada Example",`, ``, 1)
	if unset == string(b) {
		t.Fatal("fixture lacks on_behalf_of")
	}
	s, err := Load([]byte(unset))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	body := renderPR(t, s, full(), 7)
	if want := "\n\n---\n<sub>Agent-authored by [figaro](https://github.com/jack-work/figaro) 0.100.0.</sub>\n"; !strings.HasSuffix(body, want) {
		t.Fatalf("unset: want the footer naming no one %q:\n%s", want, body)
	}
	roundTrip(t, s, body, full())
	if named := renderPR(t, loadStyle(t), full(), 7); !strings.Contains(named, "<sub>Agent-authored on behalf of Ada Example by [figaro](") {
		t.Fatalf("set: want the footer naming Ada Example:\n%s", named)
	}
}

// Bodies already on GitHub carry footers naming whoever was named when they were written: a footer is recognised by
// its shape, whatever principal it names or none, so the body still reads back strictly and the footer is never a lost
// line. RED if footerRE matches only the configured principal or only one of the two shapes.
func TestAFooterIsRecognisedByItsShapeWhateverItNames(t *testing.T) {
	s := loadStyle(t)
	body := renderPR(t, s, full(), 7)
	ours := "<sub>Agent-authored on behalf of Ada Example by [figaro](https://github.com/jack-work/figaro) 0.100.0.</sub>"
	for _, footer := range []string{
		"<sub>Agent-authored on behalf of Grace Sample by [figaro](https://github.com/jack-work/figaro) 0.123.0.</sub>",
		"<sub>Agent-authored by [figaro](https://github.com/jack-work/figaro) 0.123.0.</sub>",
	} {
		posted := strings.Replace(body, ours, footer, 1)
		if posted == body {
			t.Fatal("the rendered body lacks the expected footer")
		}
		if p := Parse(s, posted); !p.Strict || !p.Styled || !reflect.DeepEqual(norm(p.Values), norm(Parse(s, body).Values)) {
			t.Errorf("%s: want a strict styled read equal to the rendered one, got strict=%v styled=%v", footer, p.Strict, p.Styled)
		}
		if lost := Unmapped(posted, body); len(lost) != 0 {
			t.Errorf("%s: the footer read as lost prose: %q", footer, lost)
		}
	}
}

// style.on_behalf_of is one trimmed line with no markup; anything else does not load (once, fail closed), so every
// footer written reads back. RED if one loads.
func TestAnOnBehalfOfThatCannotReadBackDoesNotLoad(t *testing.T) {
	b, err := os.ReadFile("testdata/schema-style.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`Ada\nExample`, `Ada\tExample`, `Ada <b>Example</b>`, ` Ada Example`, `Ada Example `, ` `} {
		raw := strings.Replace(string(b), `"on_behalf_of": "Ada Example"`, `"on_behalf_of": "`+bad+`"`, 1)
		if raw == string(b) {
			t.Fatal("fixture lacks on_behalf_of")
		}
		if _, err := Load([]byte(raw)); err == nil || !strings.Contains(err.Error(), "on_behalf_of") {
			t.Errorf("%q: want a Load refusal naming on_behalf_of, got %v", bad, err)
		}
	}
}
