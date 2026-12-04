package prbody

import (
	"reflect"
	"testing"
)

// #92s: the prose of a body taken in from outside that the body about to be written does not carry is named,
// line by line, exactly (review B3: no substring is enough). The incident row replays the shape of the 12-02
// loss (a seat filled the form from a foreign body; its "Tests:" evidence line had no slot it could write, and
// the render dropped it), with synthetic content.

const incidentBody = "Fixes #4242\n\n## What\n" +
	"Under live, a call whose store read fails renders the pod's copy and writes nothing.\n" +
	"- its store read fails: it renders the pod's copy;\n" +
	"- its turn took no proposal: the turn renders the record.\n\n" +
	"## Tests\n`copy_tests.rs`, one test per exit plus the no-write invariant.\n\n" +
	"Observed vs inferred: prod rows 11-30; tests observed at the head.\n" +
	"Tests: a remote build of c1b6c346 (tests, run 1938366): 325 passed.\n\n" +
	"---\n<sub>Agent-authored on behalf of someone by [figaro](https://example.invalid) 0.98.5.</sub>\n"

// incidentRender: the readable render of what the seat put on the form: every line but the Tests evidence.
const incidentRender = "Fixes #4242\n\n## Summary\n\n" +
	"- Under live, a call whose store read fails renders the pod's copy and writes nothing.\n" +
	"- its store read fails: it renders the pod's copy;\n- its turn took no proposal: the turn renders the record.\n\n" +
	"**Observed vs inferred:** prod rows 11-30; tests observed at the head.\n\n## Test plan\n\n" +
	"- `copy_tests.rs`, one test per exit plus the no-write invariant.\n\n## Proof of build\n\n" +
	"**Proof of build:** <!-- the run link and the commit it built -->\n\n" +
	"<!-- prbody:abc123:0123456789ab -->\n"

func TestUnmappedNamesEachLineTheRenderDoesNotCarry(t *testing.T) {
	cases := []struct {
		name, body, rendered string
		want                 []string
	}{
		{"the incident: the Tests evidence line the render drops is named", incidentBody, incidentRender,
			[]string{"Tests: a remote build of c1b6c346 (tests, run 1938366): 325 passed."}},
		{"the incident, the line moved into a test plan item: nothing named", incidentBody,
			incidentRender + "- Tests: a remote build of c1b6c346 (tests, run 1938366): 325 passed.\n", nil},
		{"a short line is held only by the same line, never by a longer one (review B3, fails open)",
			"Tests: no\nNote: change\n", "Tests: old\nNote: change the cache\n", []string{"Tests: no", "Note: change"}},
		{"a box line with its value is held by the same rendered line (review B3, fails closed)",
			"- [x] One record holds the prose. Record: docs/design/cache.md\n",
			"- [x] One record holds the prose. Record: [`docs/design/cache.md`](../docs/design/cache.md)\n", nil},
		{"a label line in plain and readable form", "Risk: none - internal\n", "**Risk:** none - internal\n", nil},
		{"a line the seat reworded is named (exact: an ack drops it)", "Observed vs inferred: prod rows 11-30.\n",
			"**Observed vs inferred:** observed - prod rows 11-30.\n", []string{"Observed vs inferred: prod rows 11-30."}},
		{"a label line whose value moved is named", "Risk: none - internal\n", "**Risk:** none - other\n", []string{"Risk: none - internal"}},
		{"a plain BEFORE/AFTER line is held by its readable split", "Risk: the cache BEFORE: kept 24 h AFTER: leaves at the round\n",
			"**Risk:** the cache\n- **BEFORE:** kept 24 h\n- **AFTER:** leaves at the round\n", nil},
		{"a readable split is held by the plain line", "**Risk:** the cache\n- **BEFORE:** kept 24 h\n- **AFTER:** leaves at the round\n",
			"Risk: the cache BEFORE: kept 24 h AFTER: leaves at the round\n", nil},
		{"one BEFORE/AFTER part missing names the line", "Risk: the cache BEFORE: kept 24 h AFTER: leaves at the round\n",
			"**Risk:** the cache\n- **BEFORE:** kept 24 h\n", []string{"Risk: the cache BEFORE: kept 24 h AFTER: leaves at the round"}},
		{"a line held only in part is named", "a remote build of abc1234: 3 passed\n", "a remote build of abc1234\n",
			[]string{"a remote build of abc1234: 3 passed"}},
		{"structure is never named: headings, rules, comments, stamp, enroll line, signature",
			"## Anything\n### Deeper\n---\n<!-- a note -->\n<!-- prbody:enroll -->\n<!-- prbody:abc123:0123456789ab -->\n<sub>Agent-authored on behalf of x by [figaro](https://example.invalid) 1.</sub>\nAgent: figaro/1.0 model=m\n",
			"", nil},
		{"a template comment is template text", "Proof of build: <!-- the job -->\n", "**Proof of build:** <!-- the run link -->\n", nil},
		{"a comment spanning lines is template text", "<!-- a note\nover two lines -->\nkept line\n", "kept line\n", nil},
		{"a repeated line is named once", "lost line\nlost line\n", "", []string{"lost line"}},
		{"CRLF line ends read alike", "kept line\r\nlost line\r\n", "kept line\n", []string{"lost line"}},
		{"an empty body names nothing", "", "anything\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Unmapped(c.body, c.rendered); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %q\nwant %q", got, c.want)
			}
		})
	}
}

// ProseLines are the lines Unmapped judges: structure left out, trimmed, once each.
func TestProseLinesLeaveStructureOut(t *testing.T) {
	got := ProseLines("## H\n  one  \n<!-- c -->\none\n---\ntwo\n<!-- prbody:enroll -->\n")
	if want := []string{"one", "two"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}
