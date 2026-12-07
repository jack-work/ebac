// Package forgetest is the fake gh shared by tests outside internal/forge:
// a package's tests call FakeGH and declare
//
//	func TestHelperProcess(t *testing.T) { forgetest.HelperProcess(t) }
//
// because the fake re-execs that package's own test binary.
package forgetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/forge/fakegql"
)

// FakeGH points GH.run at THIS test binary, re-executed as a child process
// (the same helper-process trick os/exec's own tests use), rather than an
// external shell script. A script with a `#!/usr/bin/env bash` shebang works
// on a developer machine but not inside the Nix build sandbox's checkPhase --
// there is no /usr/bin/env or /bin/bash there to resolve, so the shebang
// lookup fails and reports ENOENT confusingly on the SCRIPT's own path, not
// the missing interpreter. Re-execing the already-built Go test binary needs
// no interpreter at all.
func FakeGH(t *testing.T, scenario string) *forge.GH {
	t.Helper()
	orig := forge.ExecCommandContext
	forge.ExecCommandContext = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		cs := append([]string{"-test.run=TestHelperProcess", "--", scenario}, args...)
		return exec.CommandContext(ctx, os.Args[0], cs...)
	}
	t.Cleanup(func() { forge.ExecCommandContext = orig })
	g := forge.NewGH("unused", "microsoft.ghe.com")
	g.WriteGap = 0
	g.NoCred = true // the fake gh needs no token
	return g
}

// HelperProcess, called from TestHelperProcess, is not a real test. It is the child process FakeGH
// re-execs; gated on argv rather than an env var because GH.run overwrites
// cmd.Env wholesale right after exec.CommandContext returns (`cmd.Env =
// append(os.Environ(), "GH_HOST="+g.Host, ...)`, in gh.go) -- a real, useful
// production behaviour (it is what lets every call fix GH_HOST regardless of
// what the caller's environment happened to hold), but it silently discarded
// GO_WANT_HELPER_PROCESS=1 set by an earlier version of this fake, so the
// child ran as an ordinary no-op test and `go test`'s own "PASS\n" summary
// landed on stdout where the fake JSON was expected -- a real external `gh`
// would never emit that, so decode failed on the 'P'. An ordinary `go test`
// run never has "--" in os.Args, so that alone is enough to gate on.
func HelperProcess(t *testing.T) {
	args := os.Args
	found := false
	for len(args) > 0 {
		a := args[0]
		args = args[1:]
		if a == "--" {
			found = true
			break
		}
	}
	if !found {
		return
	}
	defer os.Exit(0)
	if len(args) == 0 {
		os.Exit(2)
	}
	scenario, rest := args[0], args[1:]

	q := fakegql.Query(rest)
	rowsOut := func(rows string) { // a `gh pr list` answer, or the same rows as a search
		if fakegql.IsSearch(q) {
			rows = fakegql.Search(q, rows)
		}
		os.Stdout.WriteString(rows)
	}
	prOut := func(doc func(number, reviewsCursor string) string) { os.Stdout.WriteString(fakegql.PRs(q, doc)) }

	switch scenario {
	case "author":
		if p := os.Getenv("EBAC_FAKE_LOG"); p != "" {
			f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintf(f, "CALL %s\n", strings.Join(rest, " "))
			f.Close()
		}
		recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		rowsOut(`[{"number":61586,"url":"https://x/pull/61586","title":"feat: one","state":"OPEN","isDraft":false,` +
			`"headRefOid":"ffff8f68aaaabbbbcccc","createdAt":"2026-10-22T20:43:20Z","updatedAt":"2026-10-22T21:00:00Z","mergedAt":"0001-01-01T00:00:00Z"},` +
			`{"number":61434,"url":"https://x/pull/61434","title":"feat: two","state":"MERGED","isDraft":false,` +
			// The merge is stamped relative to now: the form's authored key keeps a closed PR only while it was
			// updated in the last week, so a fixed date aged this fixture out of the view (2026-11-09).
			`"headRefOid":"ce1bd297dddd","createdAt":"2026-10-22T19:29:02Z","updatedAt":"` + recent + `","mergedAt":"` + recent + `"}]`)
	case "author-file":
		// The PR list is whatever the test last wrote to $EBAC_FAKE_PRS (gh pr list --json rows).
		b, err := os.ReadFile(os.Getenv("EBAC_FAKE_PRS"))
		if err != nil {
			os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
		rowsOut(string(b))
	case "author200":
		// 200 PRs, newest update first as `sort:updated-desc` returns them; it ignores --limit, so the caller's own
		// cap is what is tested. Every one was created and merged long ago: none is news after the baseline.
		if p := os.Getenv("EBAC_FAKE_LOG"); p != "" {
			f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintf(f, "CALL %s\n", strings.Join(rest, " "))
			f.Close()
		}
		base := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
		var b strings.Builder
		b.WriteString("[")
		for i := 0; i < 200; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			at := base.Add(-time.Duration(i) * time.Hour).Format(time.RFC3339)
			state, merged := "OPEN", "0001-01-01T00:00:00Z"
			if i%3 == 0 {
				state, merged = "MERGED", at
			}
			fmt.Fprintf(&b, `{"number":%d,"url":"https://x/pull/%d","title":"pr %d","state":"%s","isDraft":false,"headRefOid":"%040d",`+
				`"createdAt":"2026-09-01T00:00:00Z","updatedAt":"%s","mergedAt":"%s"}`, 70000+i, 70000+i, i, state, i, at, merged)
		}
		b.WriteString("]")
		rowsOut(b.String())
	case "prs-closed":
		// FetchPR by number: #1 open, #2 merged long ago, #3 merged an hour ago; each with one thread.
		prOut(func(num, _ string) string {
			state, merged, updated := "OPEN", false, time.Now().UTC().Format(time.RFC3339)
			switch num {
			case "2":
				state, merged, updated = "MERGED", true, "2026-01-01T00:00:00Z"
			case "3":
				state, merged, updated = "MERGED", true, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
			}
			return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{
  "number":%s,"url":"https://x/pull/%s","title":"t%s","state":%q,"isDraft":false,"merged":%v,
  "reviewDecision":"","updatedAt":%q,"baseRefName":"main","author":{"login":"a","__typename":"User"},"headRefOid":"sha%s",
  "pending":{"nodes":[]},
  "reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]},
  "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
  "reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
    {"id":"T%s","isResolved":false,"isOutdated":false,"path":"a.go","line":3,"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
      {"id":"C%s","url":"u","body":"finding","state":"SUBMITTED","createdAt":"1","updatedAt":"1","author":{"login":"amy","__typename":"User"}}]}}]}
}}}}`, num, num, num, state, merged, updated, num, num, num)
		})
	case "prs-dir":
		// Each PR is the file $EBAC_FAKE_PRS/<n>.json (its later reviews page <n>.p2.json); a PR without one is not
		// found. Every call is logged to $EBAC_FAKE_LOG as one line: CALL <aliases asked> <probe|full>.
		dir := os.Getenv("EBAC_FAKE_PRS")
		if len(rest) >= 2 && rest[0] == "api" && strings.Contains(rest[1], "/comments?since=") {
			// A PR's review comments changed since a time (REST): repos/O/R/pulls/<n>/comments?...; the answer is
			// $EBAC_FAKE_PRS/edits.<n>.json, absent = []; edits.fail makes every such call fail. Logged as:
			// CALL edits <path>.
			if p := os.Getenv("EBAC_FAKE_LOG"); p != "" {
				f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
				fmt.Fprintf(f, "CALL edits %s\n", rest[1])
				f.Close()
			}
			if _, err := os.Stat(dir + "/edits.fail"); err == nil {
				os.Stderr.WriteString("gh: Server Error (HTTP 502)\n")
				os.Exit(1)
			}
			n := strings.TrimPrefix(rest[1][:strings.Index(rest[1], "/comments?")], "repos/acme/widget/pulls/")
			b, err := os.ReadFile(dir + "/edits." + n + ".json")
			if err != nil {
				b = []byte("[]")
			}
			os.Stdout.Write(b)
			return
		}
		kind := "full"
		if !strings.Contains(q, "body") {
			kind = "probe"
		}
		var nums []string
		answer := fakegql.PRs(q, func(num, cursor string) string {
			nums = append(nums, num)
			name := num + ".json"
			if cursor != "" {
				name = num + ".p2.json"
			}
			b, err := os.ReadFile(dir + "/" + name)
			if err != nil {
				return `{"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a PullRequest with the number of ` + num + `."}]}`
			}
			return string(b)
		})
		if p := os.Getenv("EBAC_FAKE_LOG"); p != "" {
			f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintf(f, "CALL %s %s\n", strings.Join(nums, ","), kind)
			f.Close()
		}
		os.Stdout.WriteString(answer)
	case "pending":
		prOut(func(string, string) string { return pendingJSON })
	case "paginate":
		prOut(func(_, cursor string) string {
			if cursor == "" {
				return page1JSON
			}
			return page2JSON
		})
	case "post-422":
		os.Stderr.WriteString("gh: Validation Failed (HTTP 422)\n")
		os.Exit(1)
	case "post-ok", "resolve-fail", "reply-pending":
		joined := strings.Join(rest, " ")
		resolving := strings.Contains(joined, "resolveReviewThread")
		reacting := strings.Contains(joined, "addReaction")
		if scenario == "resolve-fail" && resolving {
			os.Stderr.WriteString("HTTP 502\n")
			os.Exit(1)
		}
		in, _ := io.ReadAll(os.Stdin)
		f, _ := os.OpenFile(os.Getenv("EBAC_FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintf(f, "CALL %s\t%s\n", joined, in)
		f.Close()
		if resolving {
			os.Stdout.WriteString("true\n")
		} else if strings.Contains(joined, "addPullRequestReviewThreadReply") {
			state := "SUBMITTED"
			if scenario == "reply-pending" {
				state = "PENDING"
			}
			fmt.Fprintf(os.Stdout, `{"url":"https://x/pull/1#posted","state":%q,"pullRequestReview":{"databaseId":213120916}}`+"\n", state)
		} else if reacting {
			for _, a := range rest {
				if v, ok := strings.CutPrefix(a, "c="); ok {
					os.Stdout.WriteString(v + "\n")
				}
			}
		} else {
			os.Stdout.WriteString("https://x/pull/1#posted\n")
		}
	case "post-fail":
		os.Stderr.WriteString("HTTP 502\n")
		os.Exit(1)
	default:
		os.Exit(2)
	}
}

const page1JSON = `{"data":{"repository":{"pullRequest":{
  "number":1,"url":"https://x/pull/1","title":"t","state":"OPEN","isDraft":false,"merged":false,
  "reviewDecision":"","updatedAt":"","baseRefName":"main","author":{"login":"a","__typename":"User"},
  "headRefOid":"sha1",
  "reviews":{"pageInfo":{"hasNextPage":true,"endCursor":"c1"},
    "nodes":[{"id":"r1","state":"COMMENTED","submittedAt":"t1","body":"one","author":{"login":"x","__typename":"User"}},
             {"id":"r2","state":"COMMENTED","submittedAt":"t2","body":"two","author":{"login":"x","__typename":"User"}}]},
  "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
  "reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}
}}}}`

const page2JSON = `{"data":{"repository":{"pullRequest":{
  "number":1,"url":"https://x/pull/1","title":"t","state":"OPEN","isDraft":false,"merged":false,
  "reviewDecision":"","updatedAt":"","baseRefName":"main","author":{"login":"a","__typename":"User"},
  "headRefOid":"sha1",
  "reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},
    "nodes":[{"id":"r3","state":"APPROVED","submittedAt":"t3","body":"three","author":{"login":"x","__typename":"User"}}]},
  "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
  "reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}
}}}}`

const pendingJSON = `{"data":{"repository":{"pullRequest":{
  "number":1,"url":"https://x/pull/1","title":"t","state":"OPEN","isDraft":false,"merged":false,
  "reviewDecision":"","updatedAt":"","baseRefName":"main","author":{"login":"a","__typename":"User"},
  "headRefOid":"sha1",
  "pending":{"nodes":[{"id":"PRR_p","databaseId":213120916,"createdAt":"2026-10-20T04:20:23Z","author":{"login":"jack"},"comments":{"totalCount":344}}]},
  "reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]},
  "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
  "reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
    {"id":"T1","isResolved":false,"isOutdated":false,"path":"a.go","line":3,"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
      {"id":"C1","url":"u1","body":"finding","state":"SUBMITTED","createdAt":"1","updatedAt":"1","author":{"login":"amy","__typename":"User"}},
      {"id":"C2","url":"u2","body":"fixed <!-- post:65f8310c73f49214 -->","state":"PENDING","createdAt":"2","updatedAt":"2","author":{"login":"jack","__typename":"User"}}]}}]}
}}}}`
