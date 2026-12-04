package main

import (
	"bytes"
	"context"
	"flag"
	"strings"
	"testing"
)

// #146: 'praxis issue new|split|adopt --help' prints the verb's usage (synopsis, every flag, one example) on stdout
// and exits 0; before, it printed only 'praxis: flag: help requested' and exited 1 (split read --help as its parent).

const wantNewUsage = `usage: praxis issue new --topic T --k K --n N [--parent P] --summary S --delivers D --live-change yes|no [flags]

flags:
  --approach string
        how it is done (required on a piece)
  --assignee string
        GitHub login
  --assumption value
        'proven|unproven|refuted|text|ref' (ref optional; repeatable)
  --contract-file string
        Contract section body (file)
  --critical-path value
        'path|what changes|evidence' (repeatable)
  --delivers string
        one-line Delivers
  --evidence-counts string
        the counts it returned
  --evidence-query string
        the query that finds the cases
  --evidence-window string
        the query's window
  --file value
        a file it touches (repeatable)
  --k int
        position in the stack (1..n)
  --live-change string
        yes|no: does it change live behaviour (required; yes needs --repro-file, --verify, --risk)
  --must-not-break value
        behaviour that must survive it (repeatable)
  --mutation string
        the change that must turn --verify red, and its revert; 'none: <reason>' for no code (required on a piece)
  --n int
        stack size
  --needs value
        what it waits on, 'none' when nothing (repeatable; required on a piece)
  --parent int
        parent issue number
  --queue string
        regiment queue form (@ and 32 hex) for the work entry; default: the parent's
  --repro-file string
        Repro section body (file)
  --risk value
        what can go wrong (repeatable)
  --size string
        its size
  --summary string
        one-line summary
  --topic string
        praxis topic, e.g. 'Effort ledger live'
  --verify value
        an exact command that proves it (repeatable)
  --why string
        why this piece exists (required on a piece)
  --repo owner/name
        the repository (else PRAXIS_REPO; one is required, there is no default)

example:
  praxis issue new --topic 'Effort ledger live' --k 2 --n 3 --parent 1476 --summary 'cap the live pick' --delivers 'a capped pick' --live-change yes --repro-file repro.md --why 'picks are unbounded' --approach 'cap in pick()' --file 'src/pick.rs: the cap' --needs none --verify 'cargo test -p effort -- pick::' --mutation 'drop the cap; pick:: fails; revert' --must-not-break 'golden picks.json' --size 'about 40 lines, 1 code file' --risk 'a slow pick'
`

const wantSplitUsage = `usage: praxis issue split <parent> --live-change no --child-file c1.json --child-file c2.json [--child-file ...]

flags:
  --child-file value
        JSON object of one child: summary, delivers and every leaf key (why, approach, files, needs, verify, mutation, must_not_break, size, risks); repeatable, at least two
  --live-change string
        yes|no for every child that does not set live_change itself (a live child also carries repro, verify and risks)
  --repo owner/name
        the repository (else PRAXIS_REPO; one is required, there is no default)

example:
  praxis issue split 1476 --live-change no --child-file docs.json --child-file code.json  (docs.json: {"summary": "docs first", "delivers": "the docs", "why": ..., "approach": ..., "files": [...], "needs": ["none"], "verify": [...], "mutation": ..., "must_not_break": [...], "size": ..., "risks": [...]})
`

const wantAdoptUsage = `usage: praxis issue adopt <n> --spec FILE

A REPAIR TOOL: writes the whole praxis group from FILE, any status, with NO transition check
(the standard's validator still runs). Move a status with status, done or split instead.

flags:
  --spec string
        JSON object: the praxis group (file)
  --repo owner/name
        the repository (else PRAXIS_REPO; one is required, there is no default)

example:
  praxis issue adopt 1300 --spec praxis-1300.json
`

func runHelp(t *testing.T, args ...string) (rc int, out, errOut string, f *fakeForms) {
	t.Helper()
	f = newFake()
	app, buf := testApp(f)
	var ew bytes.Buffer
	rc = run(context.Background(), app, args, &ew)
	return rc, buf.String(), ew.String(), f
}

func TestHelpOnEachVerbPrintsItsUsageAndExitsZero(t *testing.T) {
	rows := []struct {
		name string
		args []string
		want string
	}{
		{"new --help", []string{"issue", "new", "--help"}, wantNewUsage},
		{"new -h", []string{"issue", "new", "-h"}, wantNewUsage},
		{"new --help after a flag", []string{"issue", "new", "--topic", "Effort", "--help"}, wantNewUsage},
		{"split --help in the parent slot", []string{"issue", "split", "--help"}, wantSplitUsage},
		{"split <parent> --help", []string{"issue", "split", "1476", "--help"}, wantSplitUsage},
		{"adopt --help in the issue slot", []string{"issue", "adopt", "--help"}, wantAdoptUsage},
		{"adopt <n> -h", []string{"issue", "adopt", "1300", "-h"}, wantAdoptUsage},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			rc, out, errOut, f := runHelp(t, r.args...)
			if rc != 0 {
				t.Errorf("rc %d, want 0 (stderr %q)", rc, errOut)
			}
			if errOut != "" {
				t.Errorf("stderr %q, want empty", errOut)
			}
			if out != r.want {
				t.Errorf("stdout:\n%s\nwant:\n%s", out, r.want)
			}
			if len(f.sets) != 0 || len(f.deletes) != 0 {
				t.Errorf("a help request wrote forms: sets %v deletes %v", f.sets, f.deletes)
			}
		})
	}
}

// A defined flag cannot go missing from its verb's usage: walk the very FlagSet each verb parses with (and pin its
// size, so the census itself cannot pass empty).
func TestEveryDefinedFlagIsNamedInItsVerbsUsage(t *testing.T) {
	sets := []struct {
		verb  string
		fs    *flag.FlagSet
		count int
	}{
		{"new", newFlagSet(&newFlags{}), 24},
		{"split", splitFlagSet(new([]string), new(string)), 2},
		{"adopt", adoptFlagSet(new(string)), 1},
	}
	for _, s := range sets {
		text := usage(s.verb)
		n := 0
		s.fs.VisitAll(func(f *flag.Flag) {
			n++
			if !strings.Contains(text, "\n  --"+f.Name+" ") {
				t.Errorf("%s: flag --%s is not in its usage", s.verb, f.Name)
			}
		})
		if n != s.count {
			t.Errorf("%s defines %d flags, want %d", s.verb, n, s.count)
		}
	}
}

// A flag error that is not a help request still fails loudly (rc 1, the error on stderr, nothing on stdout).
func TestAnUnknownFlagStillFails(t *testing.T) {
	rc, out, errOut, _ := runHelp(t, "issue", "new", "--bogus")
	if rc != 1 || out != "" || errOut != "praxis: flag provided but not defined: -bogus\n" {
		t.Errorf("rc %d stdout %q stderr %q", rc, out, errOut)
	}
}

// review edge (#146, #146b): with no repo, help still prints, but a command line that only LOOKS like help
// ('--summary -h' makes -h a value) must be refused before it writes anything, never run with an empty repo.
func TestWithNoRepoHelpPrintsAndAnyOtherCommandIsRefusedWritingNothing(t *testing.T) {
	rows := []struct {
		name   string
		args   []string
		rc     int
		out    string
		errOut string
	}{
		{"new --help", []string{"issue", "new", "--help"}, 0, wantNewUsage, ""},
		{"split --help", []string{"issue", "split", "--help"}, 0, wantSplitUsage, ""},
		{"a -h that is a flag's value", []string{"issue", "new", "--topic", "Effort", "--k", "0", "--n", "1",
			"--summary", "-h", "--delivers", "D", "--live-change", "no"}, 1, "",
			"praxis: --summary takes a value, but the next argument \"-h\" starts with '-': write --summary=-h if that is the value\n"},
		{"status", []string{"issue", "status", "1476", "done"}, 1, "", "praxis: " + errNoRepo.Error() + "\n"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f := newFake()
			app, buf := testApp(f)
			app.Repo = ""
			var ew bytes.Buffer
			rc := run(context.Background(), app, r.args, &ew)
			if rc != r.rc || buf.String() != r.out || ew.String() != r.errOut {
				t.Errorf("rc %d stdout %q stderr %q; want rc %d stdout %q stderr %q", rc, buf.String(), ew.String(), r.rc, r.out, r.errOut)
			}
			if len(f.sets) != 0 || len(f.deletes) != 0 {
				t.Errorf("wrote forms with no repo: sets %v deletes %v", f.sets, f.deletes)
			}
		})
	}
}
