package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// #146b (incident a real issue (12-04), 12-04): a value-taking flag whose value is a separate argument starting with '-'
// is refused before anything is written ('--summary -h' made '-h' the summary and filed a real issue); the
// '--flag=-value' form stays allowed for a value that really starts with '-'. And the repository is explicit: --repo
// or PRAXIS_REPO, never an installed default; with neither, the refusal names both.

func run146b(t *testing.T, repo string, args ...string) (rc int, out, errOut string, f *fakeForms) {
	t.Helper()
	f = newFake()
	f.ensure(reg)
	f.answer = created(f)
	app, buf := testApp(f)
	app.Repo = repo
	var ew bytes.Buffer
	rc = run(context.Background(), app, args, &ew)
	return rc, buf.String(), ew.String(), f
}

func newArgs(extra ...string) []string {
	base := []string{"issue", "new", "--topic", "Effort", "--k", "0", "--n", "1", "--summary", "S", "--delivers", "D", "--live-change", "no"}
	return append(base, extra...)
}

func TestAFlagValueThatLooksLikeAFlagIsRefusedWritingNothing(t *testing.T) {
	rows := []struct {
		name, flag, value string
		args              []string
	}{
		// The live record, verbatim (the 12-04 incident's control command line, source:
		// the operator log of 2026-12-04, the live proof of #146, line 84).
		{"new: the live incident command line", "--summary", "-h", []string{"issue", "new", "--summary", "-h", "--topic", "x",
			"--k", "0", "--n", "1", "--delivers", "D", "--live-change", "no"}},
		{"new --summary -h (the incident)", "--summary", "-h", []string{"issue", "new", "--topic", "Effort", "--k", "0", "--n", "1",
			"--summary", "-h", "--delivers", "D", "--live-change", "no"}},
		{"new --topic --help", "--topic", "--help", []string{"issue", "new", "--topic", "--help", "--k", "0", "--n", "1",
			"--summary", "S", "--delivers", "D", "--live-change", "no"}},
		{"new -delivers -x (single dash)", "-delivers", "-x", []string{"issue", "new", "--topic", "Effort", "--k", "0", "--n", "1",
			"--summary", "S", "-delivers", "-x", "--live-change", "no"}},
		{"new repeatable --risk -h", "--risk", "-h", newArgs("--risk", "-h")},
		{"new --k -1 (a number too)", "--k", "-1", []string{"issue", "new", "--topic", "Effort", "--k", "-1", "--n", "1",
			"--summary", "S", "--delivers", "D", "--live-change", "no"}},
		{"split --child-file -h", "--child-file", "-h", []string{"issue", "split", "1476", "--live-change", "no", "--child-file", "-h", "--child-file", "b.json"}},
		{"adopt --spec -h", "--spec", "-h", []string{"issue", "adopt", "1300", "--spec", "-h"}},
		{"--repo -h", "--repo", "-h", newArgs("--repo", "-h")},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			rc, out, errOut, f := run146b(t, "example/repo", r.args...)
			if rc == 0 {
				t.Errorf("rc 0, want a refusal")
			}
			want := "praxis: " + r.flag + " takes a value, but the next argument " + `"` + r.value + `"` + " starts with '-'"
			if !strings.HasPrefix(errOut, want) || !strings.Contains(errOut, r.flag+"="+r.value) {
				t.Errorf("stderr %q, want it to start %q and show the %s=%s form", errOut, want, r.flag, r.value)
			}
			if out != "" {
				t.Errorf("stdout %q, want empty (no usage, no issue)", out)
			}
			if len(f.sets) != 0 || len(f.deletes) != 0 {
				t.Errorf("a refused command wrote forms: sets %v deletes %v", f.sets, f.deletes)
			}
		})
	}
}

// The escape for a value that really starts with '-': --summary=-h is a summary, not a refusal.
func TestAnEqualsFormValueStartingWithADashIsAccepted(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	var got map[string]any
	f.answer = func(id string, req map[string]any) map[string]any { got = req; return created(f)(id, req) }
	app, _ := testApp(f)
	var ew bytes.Buffer
	rc := run(context.Background(), app, []string{"issue", "new", "--topic", "Effort", "--k", "0", "--n", "1",
		"--summary=-h", "--delivers", "D", "--live-change", "no"}, &ew)
	if rc != 0 {
		t.Fatalf("rc %d stderr %q, want the issue filed", rc, ew.String())
	}
	if got["summary"] != "-h" {
		t.Errorf("the request's summary is %v, want -h", got["summary"])
	}
}

// A bool help flag after a value flag is still help, not a refused value ('--topic Effort --help').
func TestHelpAfterACompleteFlagIsStillHelp(t *testing.T) {
	rc, out, errOut, f := run146b(t, "example/repo", "issue", "new", "--topic", "Effort", "--help")
	if rc != 0 || out != wantNewUsage || errOut != "" || len(f.sets) != 0 {
		t.Errorf("rc %d stdout %q stderr %q sets %v", rc, out, errOut, f.sets)
	}
}

const wantNoRepo = "praxis: no repository: pass --repo owner/name or set PRAXIS_REPO (there is no default)\n"

// With neither --repo nor PRAXIS_REPO every writing verb is refused naming both, and writes nothing.
func TestNoRepoIsRefusedNamingBothWaysWritingNothing(t *testing.T) {
	for _, args := range [][]string{
		newArgs(),
		{"issue", "split", "1476", "--live-change", "no", "--child-file", "a.json", "--child-file", "c.json"},
		{"issue", "status", "1476", "done"},
		{"issue", "done", "1476"},
		{"issue", "adopt", "1300", "--spec", "x.json"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			rc, out, errOut, f := run146b(t, "", args...)
			if rc == 0 || out != "" || errOut != wantNoRepo {
				t.Errorf("rc %d stdout %q stderr %q; want a refusal %q", rc, out, errOut, wantNoRepo)
			}
			if len(f.sets) != 0 || len(f.deletes) != 0 {
				t.Errorf("wrote forms with no repo: sets %v deletes %v", f.sets, f.deletes)
			}
		})
	}
}

// --repo names the repository on the command line (it wins over PRAXIS_REPO), in either form.
func TestRepoFlagSetsTheRepository(t *testing.T) {
	for _, form := range [][]string{{"--repo", "octo/widgets"}, {"--repo=octo/widgets"}} {
		t.Run(strings.Join(form, " "), func(t *testing.T) {
			f := newFake()
			f.ensure(reg)
			var got map[string]any
			f.answer = func(id string, req map[string]any) map[string]any { got = req; return created(f)(id, req) }
			app, _ := testApp(f)
			app.Repo = "other/env"
			var ew bytes.Buffer
			args := append([]string{"issue", "new"}, form...)
			args = append(args, newArgs()[2:]...)
			if rc := run(context.Background(), app, args, &ew); rc != 0 {
				t.Fatalf("rc %d stderr %q", rc, ew.String())
			}
			if got["repo"] != "octo/widgets" {
				t.Errorf("the request's repo is %v, want octo/widgets from --repo", got["repo"])
			}
		})
	}
}

// --repo appears in every verb's usage.
func TestUsageNamesTheRepoFlag(t *testing.T) {
	for _, verb := range []string{"new", "split", "adopt"} {
		if !strings.Contains(usage(verb), "\n  --repo owner/name\n") {
			t.Errorf("%s usage lacks --repo:\n%s", verb, usage(verb))
		}
	}
}
