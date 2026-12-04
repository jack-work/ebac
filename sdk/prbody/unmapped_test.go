package prbody

import (
	"embed"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// #92s, #92s2: a line of a body taken in from outside is named when one of its FACT TOKENS (code span, #ref,
// number of 3+ digits, hex sha with a digit, snake_case identifier) appears nowhere in the body about to be
// written, as a whole token. A re-laid-out or reworded line that keeps its facts is not named; a line with no
// fact token is never named. The incident row replays the shape of a past loss (a seat filled the form from
// a foreign body; its "Tests:" evidence line had no slot it could write, and the render dropped it).

const incidentBody = "Fixes #4242\n\n## What\n" +
	"Under live, a call whose store read fails renders the pod's copy and writes nothing.\n" +
	"- its store read fails: it renders the pod's copy;\n" +
	"- its turn took no proposal: the turn renders the record.\n\n" +
	"## Tests\n`cache_tests.rs`, one test per exit plus the no-write invariant.\n\n" +
	"Observed vs inferred: prod rows 07-14: 512 of 538 calls went as sent; tests observed at the head.\n" +
	"Tests: a remote build of e4a7d019 (tests, run 4410273): 418 passed.\n\n" +
	"---\n<sub>Agent-authored on behalf of someone by [figaro](https://example.invalid) 0.98.5.</sub>\n"

// incidentRender: the readable render of what the seat put on the form: every fact but the Tests evidence,
// re-laid out (labels bolded, "observed -" added, the What lines as summary bullets, the code span in a plan item).
const incidentRender = "Fixes #4242\n\n## Summary\n\n" +
	"- Under live, a call whose store read fails renders the pod's copy and writes nothing.\n" +
	"- The same holds when its turn took no proposal: the turn renders the record.\n\n" +
	"**Observed vs inferred:** observed - prod rows 07-14: of 538 calls, 512 went as sent.\n\n## Test plan\n\n" +
	"- `cache_tests.rs`: one test per exit plus the no-write invariant.\n\n## Proof of build\n\n" +
	"**Proof of build:** <!-- the run link and the commit it built -->\n\n" +
	"<!-- prbody:abc123:0123456789ab -->\n"

const incidentLost = "Tests: a remote build of e4a7d019 (tests, run 4410273): 418 passed."

func TestUnmappedNamesEachLineWhoseFactsTheRenderDoesNotCarry(t *testing.T) {
	cases := []struct {
		name, body, rendered string
		want                 []string
	}{
		// the incident and its re-layout (RED under #92s's exact lines: it named the re-laid-out lines too)
		{"the incident: only the Tests evidence line is named, the re-laid-out lines are not", incidentBody, incidentRender,
			[]string{incidentLost}},
		{"the incident, the evidence moved into a test plan item: nothing named", incidentBody,
			incidentRender + "- Tests: a remote build of e4a7d019 (tests, run 4410273): 418 passed.\n", nil},
		{"the incident, the evidence reworded with every fact kept: nothing named", incidentBody,
			incidentRender + "- 418 passed at e4a7d019, run 4410273 (tests).\n", nil},
		// each token kind, kept and lost (rejecting witnesses)
		{"a number of 3+ digits dropped is named", "512 of 538 calls went as sent\n", "of 538 calls, most went as sent\n",
			[]string{"512 of 538 calls went as sent"}},
		{"a number is a whole token: 4410273 is not carried by 44102730", "run 4410273\n", "run 44102730\n",
			[]string{"run 4410273"}},
		{"a #ref is a whole token: #14 is not carried by #145", "see #14\n", "see #145\n", []string{"see #14"}},
		{"a #ref carried in a link text holds", "see #14\n", "see [#14](https://example.invalid/14)\n", nil},
		{"a sha dropped is named", "built at abc1234\n", "built at the head\n", []string{"built at abc1234"}},
		{"a sha is a whole token: abc1234 is not carried by abc12345", "built at abc1234\n", "built at abc12345\n",
			[]string{"built at abc1234"}},
		{"a code span dropped is named", "`cache_tests.rs` passed\n", "the cache tests passed\n", []string{"`cache_tests.rs` passed"}},
		{"a code span alone dropped is named", "`go vet` clean\n", "vet clean\n", []string{"`go vet` clean"}},
		{"a number is a whole token on its left too: 1234567 is not carried by 91234567", "run 1234567\n", "run 91234567\n",
			[]string{"run 1234567"}},
		{"a code span carried without its ticks holds", "`cache_tests.rs` passed\n", "cache_tests.rs passed\n", nil},
		{"a snake_case identifier dropped is named", "a_stale_read_keeps_the_copy caught it\n", "a named test caught it\n",
			[]string{"a_stale_read_keeps_the_copy caught it"}},
		{"an identifier carried inside a code span holds", "llm::a_stale_read_keeps_the_copy caught it\n",
			"- `a_stale_read_keeps_the_copy`: caught it\n", nil},
		{"a token only inside a comment of the render is not carried", "run 4410273\n", "<!-- run 4410273 -->\n",
			[]string{"run 4410273"}},
		{"a token only inside a comment spanning lines of the render is not carried", "run 4410273\n",
			"<!-- old:\nrun 4410273 -->\n", []string{"run 4410273"}},
		// a #ref is a fact only standing alone (review r1 F1): glued to a word its number still counts
		{"a repo-qualified ref kept holds", "fixed in acme/widgets#40109\n", "- fixed in acme/widgets#40109\n", nil},
		{"a repo-qualified ref dropped is named by its number", "fixed in acme/widgets#40109\n", "fixed upstream\n",
			[]string{"fixed in acme/widgets#40109"}},
		{"a board-prefixed ref kept holds", "tracked as AB#123456\n", "**Tracked:** AB#123456\n", nil},
		{"a board-prefixed ref dropped is named by its number", "tracked as AB#123456\n", "tracked\n",
			[]string{"tracked as AB#123456"}},
		{"a glued ref of 2 digits is no fact: never named", "tracked as AB#12\n", "tracked\n", nil},
		{"a ref glued to letters kept holds", "see #92s2\n", "see #92s2\n", nil},
		{"a ref glued to letters dropped is no fact: never named", "see #92s2\n", "", nil},
		// what is not a fact token (the boundaries, literally)
		{"a line with no fact token is never named, even dropped whole", "Note: change the cache\nTests: no\n", "", nil},
		{"a 2-digit number is not a token", "design rev 28\n", "", nil},
		{"a 3-digit number is a token", "design rev 328\n", "", []string{"design rev 328"}},
		{"a 6-character hex is not a token", "built at abc123\n", "", nil},
		{"a hex word with no digit is not a sha", "a defaced cache\n", "", nil},
		{"a one-sided underscore is not an identifier", "_private and trailing_\n", "", nil},
		// layout never matters
		{"a plain BEFORE/AFTER line is held by its readable split", "Risk: the cache BEFORE: kept 240 h AFTER: leaves at #77\n",
			"**Risk:** the cache\n- **BEFORE:** kept 240 h\n- **AFTER:** leaves at #77\n", nil},
		{"one BEFORE/AFTER part's fact missing names the line", "Risk: the cache BEFORE: kept 240 h AFTER: leaves at #77\n",
			"**Risk:** the cache\n- **BEFORE:** kept 240 h\n", []string{"Risk: the cache BEFORE: kept 240 h AFTER: leaves at #77"}},
		// structure and template text
		{"structure is never named: headings, rules, comments, stamp, enroll line, signature",
			"## Anything #123\n### Deeper 4567\n---\n<!-- a note 1234567 -->\n<!-- prbody:enroll -->\n<!-- prbody:abc123:0123456789ab -->\n<sub>Agent-authored on behalf of x by [figaro](https://example.invalid) 100.</sub>\nAgent: figaro/1.0 model=m 12345\n",
			"", nil},
		{"a template comment is template text", "Proof of build: <!-- run 1234567 -->\n", "**Proof of build:** <!-- the run link -->\n", nil},
		{"a comment spanning lines is template text", "<!-- a note\nover run 1234567 -->\nkept line\n", "kept line\n", nil},
		{"a repeated line is named once", "lost run 1234567\nlost run 1234567\n", "", []string{"lost run 1234567"}},
		{"CRLF line ends read alike", "kept #12\r\nlost #13\r\n", "kept #12\r\n", []string{"lost #13"}},
		{"an empty body names nothing", "", "anything 1234567\n", nil},
		{"unicode and delimiters around a token: held", "ünïcode [#15] {\"run\": 1234567}\n", "ünïcode #15 run=1234567\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Unmapped(c.body, c.rendered); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("%s: got %q\nwant %q", c.name, got, c.want)
			}
		})
	}
}

//go:embed testdata/recorded/*
var recorded embed.FS

// A recorded body (testing standard: a validator needs a fixture copied from a live record): a body a seat
// re-laid out into the template (render: the evidence line dropped; restore: every fact kept), with render-lost.txt
// the line(s) the render must be named for, written down. The repo carries a SYNTHETIC shape-alike (every
// alphanumeric run replaced by one of the same length and classes, one mapping across the three bodies, so shared
// facts stay shared; structure verbatim); the verbatim record lives private-side: a fleet flake check sets
// EBAC_PRBODY_LIVE_DIR to its copy and requires this test to PASS there. RED under exact line matching (it names
// the re-laid-out lines too: 10 vs the render, 9 vs the restore).
func TestUnmappedOnARecordedBody(t *testing.T) {
	dir := os.Getenv("EBAC_PRBODY_LIVE_DIR")
	read := func(name string) string {
		var b []byte
		var err error
		if dir != "" {
			b, err = os.ReadFile(filepath.Join(dir, name))
		} else {
			b, err = recorded.ReadFile("testdata/recorded/" + name)
		}
		if err != nil {
			t.Fatalf("record %s: %v", name, err)
		}
		return string(b)
	}
	if dir != "" {
		t.Logf("judging the LIVE record in %s", dir)
	}
	before := read("before-render.md")
	if n := len(ProseLines(before)); n != 11 {
		t.Fatalf("the recorded body has %d prose lines, want 11 (a pin must fail if its subject disappears)", n)
	}
	lost := strings.Split(strings.TrimRight(read("render-lost.txt"), "\n"), "\n")
	if len(lost) != 1 || lost[0] == "" {
		t.Fatalf("render-lost.txt holds %d line(s) %q, want exactly 1 (the Tests evidence line)", len(lost), lost)
	}
	cases := []struct {
		name, after string
		want        []string
	}{
		{"the render (re-laid out, the Tests evidence dropped): only the Tests line", "after-render.md", lost},
		{"the restore (re-laid out, every fact kept): nothing", "after-restore.md", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Unmapped(before, read(c.after)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("%s: got %d line(s) %q\nwant %q", c.name, len(got), got, c.want)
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
