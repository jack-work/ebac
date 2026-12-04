package praxis

import (
	"errors"
	"strings"
	"testing"
)

// #94: the optional quality keys and the live_change validator. Invented data only.

func livePiece() Issue {
	i := childIssue()
	i.LiveChange = LiveYes
	i.Repro = "Send a turn whose body differs from the cached prefix in the system element only."
	i.Evidence = &Evidence{Query: "Turns | where Diverged | summarize count() by Kind", Window: "7 d to 2026-11-30", Counts: "1,204 of 98,311 turns (1.2%)"}
	i.Files = []string{"src/router/effort.rs", "src/ledger/book.rs"}
	i.Verify = []string{"cargo test -p router effort::", "cargo test -p ledger"}
	i.MustNotBreak = []string{"a cached prefix stays cached across turns"}
	i.Size = "S (one function, ~60 lines)"
	i.Risks = []string{"a mis-booked turn moves the ledger's daily total"}
	// #157: the leaf sections every new piece carries
	i.Why = "diverging turns are booked as cache hits"
	i.Approach = "classify the turn before booking it"
	i.Needs = []string{"none"}
	i.Mutation = "return Hit unconditionally in classify; effort:: fails at its first assertion; revert"
	i.Assumptions = []Assumption{
		{Text: "the system element is the only one that differs", Proof: Proven, Ref: "query above"},
		{Text: "no client sends a second system element", Proof: Unproven},
	}
	i.CriticalPaths = []CriticalPath{
		{Path: "router::effort::classify", Change: "books diverging turns", Evidence: "unit rows E1-E4"},
		{Path: "KV cache prefix reuse", Change: "none", Evidence: "cache hit rate unchanged in the replay"},
	}
	return i
}

func refusedRule(t *testing.T, err error) (Rule, string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a *Refusal", err)
	}
	return r.Rule, r.Detail
}

// RED row: live_change=yes without verify is refused at create, naming verify.
func TestNewLiveChangeWithoutVerifyIsRefusedNamingIt(t *testing.T) {
	i := livePiece()
	i.Verify = nil
	rule, detail := refusedRule(t, ValidateNew(i, openParent))
	if rule != RuleLiveChangeIncomplete || !strings.Contains(detail, "verify") {
		t.Fatalf("rule %s detail %q, want %s naming verify", rule, detail, RuleLiveChangeIncomplete)
	}
	if strings.Contains(detail, "repro") || strings.Contains(detail, "risks") {
		t.Fatalf("detail %q names a key the piece has", detail)
	}
	// every missing key is named
	i.Repro, i.Risks = "", nil
	_, detail = refusedRule(t, ValidateNew(i, openParent))
	for _, k := range []string{"repro", "verify", "risks"} {
		if !strings.Contains(detail, k) {
			t.Fatalf("detail %q does not name %s", detail, k)
		}
	}
	// the sync's create path refuses it too
	if _, err := RenderNew(i, openParent); err == nil {
		t.Fatal("RenderNew rendered a live change without repro/verify/risks")
	}
}

// RED row: live_change missing is refused at create.
func TestNewWithoutLiveChangeIsRefused(t *testing.T) {
	i := childIssue()
	rule, _ := refusedRule(t, ValidateNew(i, openParent))
	if rule != RuleNoLiveChange {
		t.Fatalf("rule %s, want %s", rule, RuleNoLiveChange)
	}
	if _, err := RenderNew(i, openParent); err == nil {
		t.Fatal("RenderNew rendered a new issue without live_change")
	}
	i.LiveChange = "maybe"
	if rule, _ := refusedRule(t, ValidateNew(i, openParent)); rule != RuleBadLiveChange {
		t.Fatalf("live_change maybe: rule %s, want %s", rule, RuleBadLiveChange)
	}
}

// GREEN: live_change=no needs nothing more; a full piece passes.
func TestNewLiveChangeNoAndAFullPieceValidate(t *testing.T) {
	i := livePiece()
	i.LiveChange = LiveNo
	if err := ValidateNew(i, openParent); err != nil {
		t.Fatalf("live_change no: %v", err)
	}
	if err := ValidateNew(livePiece(), openParent); err != nil {
		t.Fatalf("full live piece: %v", err)
	}
}

// GREEN: an old piece (created before the keys) still validates and renders as before.
func TestAnOldPieceWithoutTheNewKeysStillValidates(t *testing.T) {
	i := childIssue()
	if err := Validate(i, openParent); err != nil {
		t.Fatalf("old piece: %v", err)
	}
	r, err := Render(i, openParent)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"Live change", "## Repro", "## Verify", "## Risks"} {
		if strings.Contains(r.Body, h) {
			t.Fatalf("old piece body grew %q:\n%s", h, r.Body)
		}
	}
	// a form edited later to live_change=yes is held to the rule (no create needed)
	i.LiveChange = LiveYes
	if rule, _ := refusedRule(t, Validate(i, openParent)); rule != RuleLiveChangeIncomplete {
		t.Fatalf("edited old piece: rule %s, want %s", rule, RuleLiveChangeIncomplete)
	}
}

// GREEN: a piece with all keys renders each section once, in the standard's order.
func TestAFullPieceRendersEachSectionOnceInOrder(t *testing.T) {
	r, err := RenderNew(livePiece(), openParent)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + r.Body)
	order := []string{"Live change: yes", "## Contract", "## Repro", "## Evidence", "## Files", "## Verify",
		"## Must not break", "## Size", "## Risks", "## Load-bearing assumptions", "## Critical paths"}
	last := -1
	for _, h := range order {
		if n := strings.Count(r.Body, h); n != 1 {
			t.Fatalf("%q appears %d times:\n%s", h, n, r.Body)
		}
		at := strings.Index(r.Body, h)
		if at < last {
			t.Fatalf("%q out of order:\n%s", h, r.Body)
		}
		last = at
	}
	for _, s := range []string{"cargo test -p router effort::", "| no client sends a second system element | unproven |", "| KV cache prefix reuse | none |", "1,204 of 98,311"} {
		if !strings.Contains(r.Body, s) {
			t.Fatalf("body lacks %q:\n%s", s, r.Body)
		}
	}
}

func TestAssumptionsAndCriticalPathsAreChecked(t *testing.T) {
	i := livePiece()
	i.Assumptions[1].Proof = "likely"
	if rule, _ := refusedRule(t, ValidateNew(i, openParent)); rule != RuleBadAssumption {
		t.Fatalf("proof likely: rule %s", rule)
	}
	i = livePiece()
	i.Assumptions[0].Text = " "
	if rule, _ := refusedRule(t, ValidateNew(i, openParent)); rule != RuleBadAssumption {
		t.Fatalf("empty assumption: rule %s", rule)
	}
	i = livePiece()
	i.CriticalPaths[0].Path = ""
	if rule, _ := refusedRule(t, ValidateNew(i, openParent)); rule != RuleBadCriticalPath {
		t.Fatalf("empty path: rule %s", rule)
	}
}

// The form carries the keys as the CLI writes them (lists, nested evidence) or a bare string
// where a list is expected.
func TestFromFormReadsTheQualityKeys(t *testing.T) {
	form := map[string]any{
		"praxis.topic": "T", "praxis.k": 1.0, "praxis.n": 1.0, "praxis.parent": 7.0,
		"praxis.summary": "S", "praxis.delivers": "D", "praxis.status": "claimed",
		"praxis.live_change": "yes", "praxis.repro": "R", "praxis.verify": "go test ./...",
		"praxis.risks":       []any{"r1"},
		"praxis.evidence":    map[string]any{"query": "Q", "window": "W", "counts": "C"},
		"praxis.assumptions": []any{map[string]any{"text": "A", "proof": "proven"}},
		// #157 leaf sections (a bare string where a list is expected, as the CLI may write)
		"praxis.why": "W", "praxis.approach": "A", "praxis.files": "f.go", "praxis.needs": "none",
		"praxis.mutation": "M", "praxis.must_not_break": "B", "praxis.size": "S",
	}
	i, err := FromForm(form)
	if err != nil {
		t.Fatal(err)
	}
	if i.LiveChange != "yes" || i.Repro != "R" || len(i.Verify) != 1 || i.Verify[0] != "go test ./..." ||
		i.Evidence == nil || i.Evidence.Window != "W" || len(i.Assumptions) != 1 || i.Assumptions[0].Proof != Proven {
		t.Fatalf("read %+v", i)
	}
	if err := ValidateNew(i, nil); err != nil {
		t.Fatalf("read form: %v", err)
	}
}

// Review N2/N3: a blank evidence renders no section; a fence or a path with backticks cannot
// break out of its code block.
func TestQualitySectionsHoldTheirText(t *testing.T) {
	i := livePiece()
	i.Evidence = &Evidence{Query: " ", Window: "  "}
	i.Verify = []string{"echo ```", "go test ./..."}
	i.Files = []string{"odd`name.rs"}
	r, err := RenderNew(i, openParent)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Body, "## Evidence") {
		t.Fatalf("blank evidence rendered a section:\n%s", r.Body)
	}
	if !strings.Contains(r.Body, "````\necho ```\ngo test ./...\n````\n") {
		t.Fatalf("verify fence not longer than its text:\n%s", r.Body)
	}
	if !strings.Contains(r.Body, "- odd`name.rs\n") {
		t.Fatalf("a path with a backtick was wrapped in backticks:\n%s", r.Body)
	}
}
