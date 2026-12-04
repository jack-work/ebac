// Command praxis is the thin client for praxis issues: it writes figaro
// forms and nothing else. The gh-cache sync (ebac's github-cache critic)
// renders and creates the GitHub issue from those forms; praxis never
// calls GitHub.
//
//	praxis issue new    --topic T --k K --n N [--parent P] --summary S --delivers D --live-change yes|no
//	                    [--contract-file F] [--assignee A] [--repro-file F] [--evidence-query Q --evidence-window W
//	                    --evidence-counts C] [--file P ...] [--verify CMD ...] [--must-not-break B ...] [--size S]
//	                    [--risk R ...] [--assumption 'proof|text|ref' ...] [--critical-path 'path|change|evidence' ...]
//	                    (--live-change yes needs --repro-file, --verify and --risk)
//	praxis issue split  <parent> --live-change yes|no --child "summary|delivers" [--child ...]
//	praxis issue status <n> <claimed|split|in-progress|pr-open|done> [--pr N ...]
//	praxis issue done   <n> [--pr N ...]
//	praxis issue adopt  <n> --spec FILE
//
// Contract with the sync: the new-issue contract (kept with the operator notes).
// A new issue is one request key on the gh-cache register,
// ours.praxis_new.<id>; the sync answers in sync.praxis_new.<id> and mints
// the child form ebac-gh-cache-<repo>-issue-<n>, whose praxis.* group
// praxis owns.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	ctx := context.Background()
	app := &App{
		Forms:    &FigaroForms{Bin: envOr("PRAXIS_FIGARO", "figaro")},
		Register: envOr("PRAXIS_REGISTER", "@ebac-gh-cache"),
		Repo:     os.Getenv("PRAXIS_REPO"),
		By:       os.Getenv("PRAXIS_BY"),
		Wait:     60 * time.Second,
		Poll:     2 * time.Second,
		Now:      time.Now,
		NewID:    randomID,
		Sleep:    time.Sleep,
		Out:      os.Stdout,
	}
	if app.Repo == "" && !helpRequested(os.Args[1:]) {
		fmt.Fprintln(os.Stderr, "praxis: PRAXIS_REPO is required (owner/name)")
		os.Exit(2)
	}
	os.Exit(run(ctx, app, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, app *App, args []string, errw io.Writer) int {
	if err := app.Dispatch(ctx, args); err != nil {
		if errors.Is(err, errHelp) {
			return 0
		}
		fmt.Fprintln(errw, "praxis:", err)
		return 1
	}
	return 0
}

// helpRequested: the command line asks a verb for its usage, which needs no PRAXIS_REPO (#146).
func helpRequested(args []string) bool {
	for _, a := range args {
		if isHelpArg(a) {
			return true
		}
	}
	return false
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
