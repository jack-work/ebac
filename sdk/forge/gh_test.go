package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/forge/fakegql"
	"github.com/jack-work/ebac/sdk/model"
)

// fakeGH points GH.run at THIS test binary, re-executed as a child process
// (the same helper-process trick os/exec's own tests use), rather than an
// external shell script. A script with a `#!/usr/bin/env bash` shebang works
// on a developer machine but not inside the Nix build sandbox's checkPhase --
// there is no /usr/bin/env or /bin/bash there to resolve, so the shebang
// lookup fails and reports ENOENT confusingly on the SCRIPT's own path, not
// the missing interpreter. Re-execing the already-built Go test binary needs
// no interpreter at all.
func fakeGH(t *testing.T, scenario string) *GH {
	t.Helper()
	orig := ExecCommandContext
	ExecCommandContext = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		cs := append([]string{"-test.run=TestHelperProcess", "--", scenario}, args...)
		return exec.CommandContext(ctx, os.Args[0], cs...)
	}
	t.Cleanup(func() { ExecCommandContext = orig })
	g := NewGH("unused", "microsoft.ghe.com")
	g.WriteGap = 0
	g.NoCred = true // the fake gh needs no token
	return g
}

// TestHelperProcess is not a real test. It is the child process fakeGH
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
func TestHelperProcess(t *testing.T) {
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

	switch scenario {
	case "nonjson":
		// An answer that is not JSON (a proxy's error page).
		os.Stdout.WriteString("<html>502 Bad Gateway</html>\n")
	case "cost3":
		// A read GitHub prices at 3 points (#76's process total and pacer settle).
		os.Stdout.WriteString(`{"data":{"rateLimit":{"cost":3,"remaining":4700,"resetAt":"2026-11-25T17:00:00Z"},"viewer":{"login":"ours"}}}`)
	case "mutate":
		// Echo the argv (after the binary) as the mutation's data, so a test sees exactly what gh was given.
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"argv": rest}})
		os.Stdout.Write(b)
	case "mutate-refused":
		// GitHub's shape for a refused mutation: null data plus an error (gh exits 0 on this with -f query=).
		os.Stdout.WriteString(`{"data":{"addLabelsToLabelable":null},"errors":[{"type":"FORBIDDEN","path":["addLabelsToLabelable"],"message":"Resource not accessible by integration"}]}`)
	case "partial":
		// The measured GHE shape of an aliased read naming a missing PR: null data, a NOT_FOUND on its path.
		os.Stdout.WriteString(`{"data":{"rateLimit":{"cost":1,"remaining":4888,"resetAt":"2026-11-20T05:00:00Z"},"r0":{"p1":{"number":1},"p99999999":null}},` +
			`"errors":[{"type":"NOT_FOUND","path":["r0","p99999999"],"locations":[{"line":1,"column":2}],"message":"Could not resolve to a PullRequest with the number of 99999999."}]}`)
	case "files":
		// GHE's pulls/<n>/files (#135), as measured on GHE 12-03: an
		// explicit &page=N on the repos/ path answers that page; `gh api --paginate` follows GHE's Link
		// rel=next to /repositories/<id>/..., which answers 403, so --paginate over more than one page fails.
		// State (the parent's env, which GH.run passes on): FAKE_FILES_DIR holds calls.log (one argv per
		// call) and per-page failure counters; FAKE_FILES_TOTAL the PR's file count; FAKE_FILES_FAIL
		// "<page>:<times>" fails that page with a 403 the first <times> calls.
		os.Exit(fakeFiles(rest))
	case "compare":
		// gh api repos/R/compare/BASE...HEAD -q '<jq>': HEAD names the answer; stdout is what the jq prints.
		var head string
		for _, a := range rest {
			if _, after, ok := strings.Cut(a, "/compare/"); ok {
				_, head, _ = strings.Cut(after, "...")
			}
		}
		switch head {
		case "ahead":
			os.Stdout.WriteString("ahead 0\n")
		case "behind":
			os.Stdout.WriteString("behind 3\n")
		case "diverged":
			os.Stdout.WriteString("diverged 2\n")
		case "identical":
			os.Stdout.WriteString("identical 0\n")
		case "gone":
			os.Stderr.WriteString("gh: Not Found (HTTP 404)\n")
			os.Exit(1)
		case "nobase":
			os.Stderr.WriteString("gh: No common ancestor between base and head. (HTTP 422)\n")
			os.Exit(1)
		default:
			os.Stderr.WriteString("gh: Server Error (HTTP 502)\n")
			os.Exit(1)
		}
	case "author":
		if p := os.Getenv("EBAC_FAKE_LOG"); p != "" {
			f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintf(f, "CALL %s\n", strings.Join(rest, " "))
			f.Close()
		}
		os.Stdout.WriteString(`[{"number":61586,"url":"https://x/pull/61586","title":"feat: one","state":"OPEN","isDraft":false,` +
			`"headRefOid":"ffff8f68aaaabbbbcccc","createdAt":"2026-10-22T20:43:20Z","updatedAt":"2026-10-22T21:00:00Z","mergedAt":"0001-01-01T00:00:00Z"},` +
			`{"number":61434,"url":"https://x/pull/61434","title":"feat: two","state":"MERGED","isDraft":false,` +
			`"headRefOid":"ce1bd297dddd","createdAt":"2026-10-22T19:29:02Z","updatedAt":"2026-10-22T20:56:29Z","mergedAt":"2026-10-22T20:56:29Z"}]`)
	case "pending":
		os.Stdout.WriteString(pendingJSON)
	case "refs":
		// one aliased ref query: every branch but "gone" points at sha-<branch>.
		repo := map[string]any{}
		for _, m := range regexp.MustCompile(`(b\d+): ref\(qualifiedName:"refs/heads/([^"]+)"\)`).FindAllStringSubmatch(q, -1) {
			repo[m[1]] = nil
			if m[2] != "gone" {
				repo[m[1]] = map[string]any{"target": map[string]any{"oid": "sha-" + m[2]}}
			}
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4000, "resetAt": "2026-11-19T07:00:00Z"}, "repository": repo}})
		os.Stdout.Write(b)
	case "paginate":
		os.Stdout.WriteString(fakegql.PRs(q, func(_, cursor string) string {
			if cursor == "" {
				return page1JSON
			}
			return page2JSON
		}))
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
	case "partial-exit1":
		// #124: gh exits 1 on a reply that carries GraphQL errors, after
		// printing it (measured: 'marks read: gh api graphql -f query=<17191 B>:
		// gh: Could not resolve to an Issue with the number of 952600.').
		os.Stdout.WriteString(`{"data":{"rateLimit":{"cost":1,"remaining":4888,"resetAt":"2026-12-02T12:00:00Z"},"r0":{"p1":{"number":1},"i952600":null}},` +
			`"errors":[{"type":"NOT_FOUND","path":["r0","i952600"],"message":"Could not resolve to an Issue with the number of 952600."}]}`)
		os.Stderr.WriteString("gh: Could not resolve to an Issue with the number of 952600.\n")
		os.Exit(1)
	case "refused-exit1":
		// A refused call: no data, an error (a rate limit); gh exits 1.
		os.Stdout.WriteString(`{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`)
		os.Stderr.WriteString("gh: API rate limit exceeded\n")
		os.Exit(1)
	case "truncated-wide", "eof-wide":
		// #121 incident replay: GHE answered a ~10.8 s aliased read with HTTP
		// 200 and a body cut after its first 15 bytes (proxy audit 04:42:20Z,
		// 06:42:06Z, 10:16:43Z 2026-12-02: status=200 bytes=15). gh either
		// prints those bytes and exits 0 (truncated-wide) or fails reading the
		// body (eof-wide). A query of 1-2 PRs answers whole.
		if n := len(regexp.MustCompile(`p\d+: repository\(`).FindAllString(q, -1)); n > 2 {
			if scenario == "eof-wide" {
				os.Stderr.WriteString("unexpected EOF\n")
				os.Exit(1)
			}
			os.Stdout.WriteString(`{"data":{"repos`)
			return
		}
		os.Stdout.WriteString(fakegql.PRs(q, func(_, _ string) string { return page2JSON }))
	case "truncated-one":
		// One PR (#103) is cut short whatever the batch; every other answers.
		if strings.Contains(q, "number:103)") {
			os.Stdout.WriteString(`{"data":{"repos`)
			return
		}
		os.Stdout.WriteString(fakegql.PRs(q, func(_, _ string) string { return page2JSON }))
	case "timeout-wide", "ratelimit-wide":
		// #97: GHE fails a query of more than 2 PRs on its side (or, for
		// ratelimit-wide, refuses it on rate); 1-2 PRs answer.
		if n := len(regexp.MustCompile(`p\d+: repository\(`).FindAllString(q, -1)); n > 2 {
			if scenario == "ratelimit-wide" {
				os.Stderr.WriteString("gh: API rate limit exceeded (HTTP 403)\n")
			} else {
				os.Stderr.WriteString("gh: Something went wrong while executing your query. This may be the result of a timeout, or it could be a GitHub bug.\n")
			}
			os.Exit(1)
		}
		os.Stdout.WriteString(fakegql.PRs(q, func(_, _ string) string { return page2JSON }))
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

// Observed live on example-org/example-repo#24485: by the time it had gone through a dozen
// automated review rounds it carried well over a hundred individual Review
// nodes, all fetched through a single `reviews(last:30)` with no cursor at
// all. FetchPR only ever looked at page 0, so anything before the newest 30
// was silently dropped -- with nothing in the response distinguishing "there
// are only 30" from "we didn't ask for the rest." A critic could report "no
// new reviews" while reviews genuinely existed just outside the window.
func TestFetchPRPaginatesReviewsNotJustTheNewest30(t *testing.T) {
	g := fakeGH(t, "paginate")
	st, err := g.FetchPR(context.Background(), "example-org", "example-repo", 1)
	if err != nil {
		t.Fatalf("FetchPR: %v", err)
	}
	if !st.Complete {
		t.Fatalf("both pages exhausted their cursors; Complete should be true")
	}
	want := []string{"r1", "r2", "r3"}
	for _, id := range want {
		if _, ok := st.Reviews[id]; !ok {
			t.Errorf("review %s missing: only got %d review(s) (%v) -- reviews truncated to a single page again",
				id, len(st.Reviews), reviewIDs(st))
		}
	}
	if len(st.Reviews) != len(want) {
		t.Errorf("got %d reviews, want exactly %d: %v", len(st.Reviews), len(want), reviewIDs(st))
	}
}

func reviewIDs(st *model.PRState) []string {
	var out []string
	for id := range st.Reviews {
		out = append(out, id)
	}
	return out
}

func TestForgeHost(t *testing.T) {
	ghe := model.PRRef{URL: "https://microsoft.ghe.com/example-org/example-repo/pull/42612"}
	pub := model.PRRef{URL: "https://github.com/acme/widget/pull/1"}
	slug := model.PRRef{Owner: "acme", Repo: "widget", Number: 2}
	for _, tc := range []struct {
		name string
		refs []model.PRRef
		want string
		bad  bool
	}{
		{name: "url names the host", refs: []model.PRRef{ghe}, want: "microsoft.ghe.com"},
		{name: "slug takes the fallback", refs: []model.PRRef{slug}, want: "fallback.example"},
		{name: "no refs takes the fallback", want: "fallback.example"},
		{name: "two forges is an error", refs: []model.PRRef{ghe, pub}, bad: true},
	} {
		got, err := model.ForgeHost(tc.refs, "fallback.example")
		if tc.bad != (err != nil) || got != tc.want && !tc.bad {
			t.Errorf("%s: got %q, %v", tc.name, got, err)
		}
	}
}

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

func TestClientErrorIsFinalExceptRateLimits(t *testing.T) {
	for msg, final := range map[string]bool{
		"gh: Validation Failed (HTTP 422)":       true,
		"gh: Not Found (HTTP 404)":               true,
		"gh: API rate limit exceeded (HTTP 429)": false,
		"gh: Bad Gateway (HTTP 502)":             false,
		"gh timed out after 90s":                 false,
	} {
		if got := ClientError(errors.New(msg)) != ""; got != final {
			t.Errorf("%q: final=%v, want %v", msg, got, final)
		}
	}
}

func TestIsBot(t *testing.T) {
	for _, tc := range []struct {
		a    gqlAuthor
		want bool
	}{
		{gqlAuthor{Login: "copilot-pull-request-reviewer", Typename: "Bot"}, true},
		{gqlAuthor{Login: "some-app[bot]", Typename: "User"}, true},
		{gqlAuthor{Login: "coderabbitai", Typename: "User"}, true},
		{gqlAuthor{Login: "alice", Typename: "User"}, false},
	} {
		if got := isBot(tc.a); got != tc.want {
			t.Errorf("isBot(%s) = %v, want %v", tc.a.Login, got, tc.want)
		}
	}
}

// Descends is true only for a strict descendant (ahead, behind by 0). Every
// definite no is false with no error; only a failed call is an error.
func TestDescends(t *testing.T) {
	g := fakeGH(t, "compare")
	for head, want := range map[string]bool{"ahead": true, "behind": false, "diverged": false, "identical": false, "gone": false, "nobase": false} {
		got, err := g.Descends(context.Background(), "example-org/example-repo", "jobsha", head)
		if err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v, no error", head, got, err, want)
		}
	}
	if got, err := g.Descends(context.Background(), "example-org/example-repo", "jobsha", "boom"); err == nil || got || !strings.Contains(err.Error(), "502") {
		t.Fatalf("a failed call: %v, %v; want an error naming it", got, err)
	}
}

// A failing gh call's error names a GraphQL query (and any long -f value) by its size, never its text.
func TestShownArgsHideTheQuery(t *testing.T) {
	q := "query={" + strings.Repeat("x", 5000) + "}"
	got := strings.Join(shownArgs([]string{"api", "graphql", "-f", q, "-f", "owner=example-org"}), " ")
	if got != "api graphql -f query=<5002 B> -f owner=example-org" {
		t.Fatalf("shown %q", got)
	}
}

// Every branch tip in ONE GraphQL call (it was one REST call a branch); a gone branch is "".
func TestBranchTipsOneCall(t *testing.T) {
	g := fakeGH(t, "refs")
	tips, err := g.BranchTips(context.Background(), "example-org/example-repo", []string{"main", "stack/x", "gone"})
	if err != nil {
		t.Fatal(err)
	}
	if tips["main"] != "sha-main" || tips["stack/x"] != "sha-stack/x" || tips["gone"] != "" || len(tips) != 3 {
		t.Fatalf("tips %v", tips)
	}
	if sp := g.Spent(); sp.All != 1 || sp.Calls != 1 || sp.Points != 1 || sp.String() != "graphql 1 call(s), 1 point(s), 4000 left; rest 0 call(s)" ||
		!sp.ResetAt.Equal(time.Date(2026, 11, 19, 7, 0, 0, 0, time.UTC)) {
		t.Fatalf("spend %+v %q", sp, sp)
	}
}

// An aliased read naming a missing PR answers the others and returns the NOT_FOUND by path, where GraphQL fails the
// whole call. RED if GraphQLPartial drops the data or the error's type/path.
func TestGraphQLPartialKeepsTheAnsweredAliases(t *testing.T) {
	g := fakeGH(t, "partial")
	data, errs, err := g.GraphQLPartial(context.Background(), `{ r0: repository(owner:"example-org",name:"example-repo"){ p1: pullRequest(number:1){number} p99999999: pullRequest(number:99999999){number} } }`)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"r0":{"p1":{"number":1},"p99999999":null}}` {
		t.Fatalf("data %s", data)
	}
	if len(errs) != 1 || errs[0].Type != "NOT_FOUND" || strings.Join(errs[0].Path, "/") != "r0/p99999999" ||
		errs[0].Message != "Could not resolve to a PullRequest with the number of 99999999." {
		t.Fatalf("errs %+v", errs)
	}
	if _, err := g.GraphQL(context.Background(), `{ r0: repository(owner:"example-org",name:"example-repo"){ p1: pullRequest(number:1){number} } }`); err == nil ||
		err.Error() != "graphql: Could not resolve to a PullRequest with the number of 99999999." {
		t.Fatalf("GraphQL on the same answer: %v", err)
	}
}

// Mutate hands gh the mutation and each variable as one -f argument, sorted by name, the body verbatim (quotes,
// newlines, a leading @ or = are not interpreted by -f); it counts one call of one point; an error beside the data
// fails the write with its type and message. RED if the variables are reordered, re-quoted or dropped, or the
// error beside the data is ignored.
func TestMutateSendsVariablesVerbatimAndFailsOnAnyError(t *testing.T) {
	g := fakeGH(t, "mutate")
	body := "line one \"quoted\"\n## heading\n@not-a-file =x"
	data, err := g.Mutate(context.Background(), `mutation($b:String!){x(input:{body:$b}){y}}`, map[string]string{"b": body, "a": "first"})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Argv []string `json:"argv"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"api", "graphql", "-f", `query=mutation($b:String!){x(input:{body:$b}){y}}`, "-f", "a=first", "-f", "b=" + body}
	if strings.Join(got.Argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv\n got %q\nwant %q", got.Argv, want)
	}
	if s := g.Spent(); s.Calls != 1 || s.Points != 1 || s.All != 1 {
		t.Fatalf("spend %+v, want 1 call, 1 point, 1 gh call", s)
	}
	r := fakeGH(t, "mutate-refused")
	if _, err := r.Mutate(context.Background(), `mutation{addLabelsToLabelable(input:{labelableId:"PR_1",labelIds:["LA_1"]}){clientMutationId}}`, nil); err == nil ||
		err.Error() != "mutation: FORBIDDEN Resource not accessible by integration" {
		t.Fatalf("refused mutation: %v", err)
	}
}
