package praxis

import (
	"strings"
	"testing"
)

func confessTree() map[int]Issue {
	return map[int]Issue{
		100: {Number: 100, Topic: "Async stamp", K: 0, N: 3, Summary: "root", Delivers: "d", Status: Split},
		101: {Number: 101, Topic: "Async stamp", K: 1, N: 3, Parent: 100, Summary: "slot", Delivers: "d", Status: InProgress,
			Files:  []string{"crates/slot/src/lib.rs: the slot store", "crates/slot/tests/slot_test.rs: rows"},
			Verify: []string{"cargo test -p slot slot_test"}},
		102: {Number: 102, Topic: "Async stamp", K: 2, N: 3, Parent: 100, Summary: "stamp", Delivers: "d", Status: Claimed},
		103: {Number: 103, Topic: "Async stamp", K: 3, N: 3, Parent: 100, Summary: "cli", Delivers: "d", Status: Claimed},
	}
}

// rule (a refusal's rule) is declared in leaf157b_test.go.

// C1-C4: the deviations of a merged change against the plan.
func TestDeviations(t *testing.T) {
	is := confessTree()[101]
	body := "Summary\n\n## Follow-up\n- move the cache to Redis\n- drop the fallback\n\n## Test plan\n- ran it\n"
	cases := []struct {
		name    string
		changed []string
		body    string
		threads []string
		want    []string // kind:ref|note
	}{
		{"C0 as planned", []string{"crates/slot/src/lib.rs", "crates/slot/tests/slot_test.rs"}, "", nil, nil},
		{"C1 unplanned file", []string{"crates/slot/src/lib.rs", "crates/slot/tests/slot_test.rs", "crates/orch/src/main.rs"}, "", nil,
			[]string{"unplanned-file:crates/orch/src/main.rs"}},
		{"C2 dropped file + C3 untested check", []string{"crates/slot/src/lib.rs"}, "", nil,
			[]string{"dropped-file:crates/slot/tests/slot_test.rs", "untested-check:cargo test -p slot slot_test"}},
		{"C4 deferred lines + open thread", []string{"crates/slot/src/lib.rs", "crates/slot/tests/slot_test.rs"}, body, []string{"crates/slot/src/lib.rs"},
			[]string{"deferred:drop the fallback", "deferred:move the cache to Redis", "open-thread:crates/slot/src/lib.rs"}},
		{"basename match counts as planned", []string{"other/place/lib.rs", "crates/slot/tests/slot_test.rs"}, "", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Deviations(is, c.changed, c.body, c.threads)
			var s []string
			for _, d := range got {
				s = append(s, d.Kind+":"+d.Ref+d.Note)
			}
			if strings.Join(s, "\n") != strings.Join(c.want, "\n") {
				t.Fatalf("deviations\n got %q\nwant %q", s, c.want)
			}
			wantV := AsPlanned
			if len(c.want) > 0 {
				wantV = Deviated
			}
			if v := VerdictOf(got); v != wantV {
				t.Fatalf("verdict %s, want %s", v, wantV)
			}
		})
	}
}

// C5-C6 + ops: a confession is a praxis onto the EXISTING hierarchy, never a parallel tree.
func TestValidateConfession(t *testing.T) {
	tree := confessTree()
	ok := Confession{Trigger: "merge #900", Issue: 101, Verdict: Deviated}
	cases := []struct {
		name string
		c    func(Confession) Confession
		want Rule
	}{
		{"as-planned, no ops", func(c Confession) Confession { c.Verdict = AsPlanned; return c }, ""},
		{"C6 deviated without ops refused", func(c Confession) Confession { return c }, RuleConfessNoOps},
		{"deviated with no_restructure", func(c Confession) Confession { c.NoRestructure = "the deviation is cosmetic"; return c }, ""},
		{"bad trigger", func(c Confession) Confession { c.Trigger = "because"; c.NoRestructure = "x"; return c }, RuleConfessBadTrigger},
		{"manual trigger", func(c Confession) Confession {
			c.Trigger = "manual: re-praxis issue 0"
			c.NoRestructure = "x"
			return c
		}, ""},
		{"issue outside the stack", func(c Confession) Confession { c.Issue = 999; c.NoRestructure = "x"; return c }, RuleConfessUnknown},
		{"reparent + reorder + add + retire + update", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpReparent, Issue: 103, Parent: 101}, {Op: OpReorder, Issue: 102, K: 1},
				{Op: OpAdd, Parent: 101, K: 2, Keys: map[string]any{"summary": "carry"}},
				{Op: OpRetire, Issue: 102, Reason: "obsolete"}, {Op: OpUpdate, Issue: 101, Keys: map[string]any{"delivers": "new"}}}
			return c
		}, ""},
		{"C5 add a new issue 0 (parallel tree)", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpAdd, Parent: 100, K: 0, Keys: map[string]any{"summary": "a second root"}}}
			return c
		}, RuleConfessParallel},
		{"C5 reparent the issue 0", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpReparent, Issue: 100, Parent: 101}}
			return c
		}, RuleConfessParallel},
		{"C5 unknown target", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpReparent, Issue: 101, Parent: 555}}
			return c
		}, RuleConfessUnknown},
		{"C5 cycle", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpReparent, Issue: 101, Parent: 102}, {Op: OpReparent, Issue: 102, Parent: 101}}
			return c
		}, RuleConfessCycle},
		{"update may not move a piece", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpUpdate, Issue: 101, Keys: map[string]any{"parent": 102}}}
			return c
		}, RuleConfessBadOp},
		{"retire needs a reason", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpRetire, Issue: 102}}
			return c
		}, RuleConfessBadOp},
		{"unknown op", func(c Confession) Confession { c.Ops = []Op{{Op: "delete", Issue: 102}}; return c }, RuleConfessBadOp},
		// review r1 B3: update may not reshape the tree; the ops' end state keeps one k per live slot
		{"B3 update k=0 (a second issue 0)", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpUpdate, Issue: 102, Keys: map[string]any{"k": 0}}}
			return c
		}, RuleConfessBadOp},
		{"B3 update children (graft a foreign issue)", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpUpdate, Issue: 100, Keys: map[string]any{"children": []any{999}}}}
			return c
		}, RuleConfessBadOp},
		{"B3 update status skips the edge table", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpUpdate, Issue: 102, Keys: map[string]any{"status": "done"}}}
			return c
		}, RuleConfessBadOp},
		{"B3 reorder the issue 0", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpReorder, Issue: 100, K: 2}}
			return c
		}, RuleConfessParallel},
		{"B3 sibling k collision", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpReorder, Issue: 102, K: 1}}
			return c
		}, RuleConfessBadOp},
		{"B3 add onto a taken k", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpAdd, Parent: 100, K: 3, Keys: map[string]any{"summary": "x"}}}
			return c
		}, RuleConfessBadOp},
		{"k reused by a retired sibling is free", func(c Confession) Confession {
			c.Ops = []Op{{Op: OpRetire, Issue: 101, Reason: "obsolete"}, {Op: OpReorder, Issue: 102, K: 1}}
			return c
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := rule(ValidateConfession(c.c(ok), tree)); got != c.want {
				t.Fatalf("rule %q, want %q", got, c.want)
			}
		})
	}
}

func TestConfessionComment(t *testing.T) {
	c := Confession{Trigger: "merge #900", Issue: 101, Verdict: Deviated,
		Deviations: []Deviation{{Kind: DevUnplannedFile, Ref: "crates/orch/src/main.rs"}},
		Ops:        []Op{{Op: OpReparent, Issue: 103, Parent: 101}, {Op: OpRetire, Issue: 102, Reason: "obsolete"}}}
	got := ConfessionComment(c, "")
	for _, want := range []string{"**Confession:** #101 deviated from its plan (merge #900).", "- unplanned-file: `crates/orch/src/main.rs`",
		"- #103 moved under #101", "- #102 retired (obsolete)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("comment lacks %q:\n%s", want, got)
		}
	}
	if !strings.Contains(ConfessionComment(Confession{Trigger: "merge #1", Issue: 5, Verdict: AsPlanned}, ""), "built as planned") {
		t.Fatal("as-planned comment")
	}
}
