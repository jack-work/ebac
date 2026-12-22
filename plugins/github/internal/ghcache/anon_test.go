package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// The anonymous reader (anon.go) serves the marks and deep reads over unauthenticated REST. Fixtures are synthetic:
// example/repo, issues 3 to 6, a pull request 9, invented ids and logins.

type restWorld struct {
	t      *testing.T
	issues map[int]*Issue
	prs    map[int]bool
	bots   map[string]bool
	mu     sync.Mutex
	paths  []string
	creds  []string
	left   int
	status int
}

func newRESTWorld(t *testing.T, issues ...*Issue) (*restWorld, *httptest.Server) {
	w := &restWorld{t: t, issues: map[int]*Issue{}, prs: map[int]bool{}, bots: map[string]bool{}, left: 60}
	for _, is := range issues {
		w.issues[is.Number] = is
	}
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)
	return w, srv
}

func (w *restWorld) user(l *Login) any {
	if l == nil {
		return nil
	}
	if w.bots[l.Login] {
		return map[string]any{"login": l.Login + "[bot]", "type": "Bot"}
	}
	return map[string]any{"login": l.Login, "type": "User"}
}

func (w *restWorld) rest(is *Issue) map[string]any {
	labels := []any{}
	for _, l := range is.Labels.Nodes {
		labels = append(labels, map[string]any{"name": l.Name})
	}
	return map[string]any{"node_id": is.ID, "number": is.Number, "html_url": is.URL, "title": is.Title, "body": is.Body,
		"state": strings.ToLower(is.State), "updated_at": is.UpdatedAt, "created_at": is.CreatedAt, "user": w.user(is.Author),
		"labels": labels, "comments": is.Comments.TotalCount}
}

func (w *restWorld) pr(n int) map[string]any {
	return map[string]any{"node_id": fmt.Sprintf("PR_%08d", n), "number": n, "state": "open", "updated_at": "2026-11-20T04:00:00Z",
		"comments": 0, "pull_request": map[string]any{"url": "https://example.invalid/pulls/" + strconv.Itoa(n)}}
}

func (w *restWorld) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.paths = append(w.paths, r.URL.RequestURI())
	for _, h := range []string{"Authorization", "Cookie", "X-GitHub-Token"} {
		if v := r.Header.Get(h); v != "" {
			w.creds = append(w.creds, h)
		}
	}
	w.left--
	rw.Header().Set("X-RateLimit-Limit", "60")
	rw.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(w.left, 0)))
	rw.Header().Set("X-RateLimit-Reset", "1795000000")
	if w.status != 0 {
		rw.WriteHeader(w.status)
		_, _ = rw.Write([]byte(`{"message":"API rate limit exceeded"}`))
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 || parts[0] != "repos" || parts[1]+"/"+parts[2] != "example/repo" || parts[3] != "issues" {
		http.NotFound(rw, r)
		return
	}
	var out any
	switch len(parts) {
	case 4:
		var items []map[string]any
		for _, is := range w.issues {
			items = append(items, w.rest(is))
		}
		for n := range w.prs {
			items = append(items, w.pr(n))
		}
		sort.Slice(items, func(i, j int) bool { return items[i]["number"].(int) > items[j]["number"].(int) })
		out = items
	case 5, 6:
		n, _ := strconv.Atoi(parts[4])
		is := w.issues[n]
		switch {
		case w.prs[n] && len(parts) == 5:
			out = w.pr(n)
		case is == nil:
			http.NotFound(rw, r)
			return
		case len(parts) == 5:
			out = w.rest(is)
		default:
			per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			cs := is.Comments.Nodes
			from, to := min((page-1)*per, len(cs)), min(page*per, len(cs))
			var items []map[string]any
			for _, c := range cs[from:to] {
				items = append(items, map[string]any{"node_id": c.ID, "user": w.user(c.Author), "body": c.Body,
					"created_at": c.CreatedAt, "updated_at": c.UpdatedAt, "html_url": c.URL})
			}
			out = items
		}
	}
	_ = json.NewEncoder(rw).Encode(out)
}

func anonIssues() []*Issue {
	a := synthIssue(3, "someone", "## Part of\n#2\n", cmt("IC_00000031", "someone", "first"), cmt("IC_00000032", "helper", "second"))
	a.Labels.TotalCount = 2
	a.Labels.Nodes = append(a.Labels.Nodes, struct {
		Name string `json:"name"`
	}{"praxis"}, struct {
		Name string `json:"name"`
	}{"topic"})
	b := synthIssue(4, "someone", "closed piece")
	b.State, b.UpdatedAt = "CLOSED", "2026-11-20T03:00:00Z"
	c := synthIssue(6, "other-person", "", cmt("IC_00000061", "helper", "a bot's note"))
	return []*Issue{a, b, c}
}

const anonRule = `{"repos":["example/repo"],"rules":[{"repo":"example/repo","issues":[3,4,5,6]}]}`

// The same issues read through GraphQL (fakeGH) and through anonymous REST give the same form writes (gh, parsed,
// sync and the entity cache with its marks), a bot's login as GraphQL names it; the REST round is one list call, one per number the list lacks and one per
// issue with comments, and no request carries a credential (the environment's tokens included). RED if a REST
// field maps differently, an alias goes missing, or any header carries a credential.
func TestAnonymousRoundMatchesTheGraphQLRound(t *testing.T) {
	t.Setenv("GH_TOKEN", "synthetic-not-a-token")
	t.Setenv("GITHUB_TOKEN", "synthetic-not-a-token")
	c, ttl := cfg(t, anonRule)
	gql := issueWorld(t, anonIssues()...)
	want, _ := round(t, gql, State{}, c, ttl, t0)

	world, srv := newRESTWorld(t, anonIssues()...)
	world.bots["helper"] = true
	world.prs[9] = true
	anon := NewAnon(srv.URL, srv.Client())
	got, err := Run(context.Background(), anon, State{}, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0, Children: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	if keys(got) != keys(want) || keys(got) == "" {
		t.Fatalf("writes %q, want %q", keys(got), keys(want))
	}
	for i := range want.Forms {
		w, g := model.MustJSON(want.Forms[i]), model.MustJSON(got.Forms[i])
		if string(w) != string(g) {
			t.Errorf("form %s:\n got %s\nwant %s", want.Forms[i].Key, g, w)
		}
	}
	wantPaths := []string{
		"/repos/example/repo/issues?state=all&sort=updated&direction=desc&per_page=100",
		"/repos/example/repo/issues/5",
		"/repos/example/repo/issues/3/comments?per_page=100&page=1",
		"/repos/example/repo/issues/6/comments?per_page=100&page=1",
	}
	if strings.Join(world.paths, "\n") != strings.Join(wantPaths, "\n") {
		t.Errorf("requests:\n%s\nwant\n%s", strings.Join(world.paths, "\n"), strings.Join(wantPaths, "\n"))
	}
	if len(world.creds) > 0 {
		t.Errorf("credential headers sent: %v", world.creds)
	}
	if s := anon.Spent(); s.All != 4 || s.Calls != 0 || anon.Rate() != "4 REST call(s), 56 of 60 left, resets 2026-11-18T11:06:40Z" {
		t.Errorf("spent %+v, rate %q", s, anon.Rate())
	}
}

// One listed issue is asked by number, not by the list (the list only pays when it answers more than one).
func TestAnonymousOneIssueIsOneCall(t *testing.T) {
	world, srv := newRESTWorld(t, anonIssues()[1])
	c, ttl := cfg(t, `{"repos":["example/repo"],"rules":[{"repo":"example/repo","issues":[4]}]}`)
	anon := NewAnon(srv.URL, srv.Client())
	r, err := Run(context.Background(), anon, State{}, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0, Children: map[string]string{}})
	if err != nil || keys(r) != "repo-issue-4" {
		t.Fatalf("writes %q, err %v", keys(r), err)
	}
	if strings.Join(world.paths, ",") != "/repos/example/repo/issues/4" {
		t.Fatalf("requests %v", world.paths)
	}
}

// What an anonymous critic cannot read is refused out loud: a listed number that is a pull request, and a spent rate
// limit, fail the round or are named unread (which the plugin counts a failure), and nothing is written for them; GraphQL, writes and ls-refs are refused without a request. RED if any of them is
// read as something else or a request goes out for them.
func TestAnonymousRefusesWhatItCannotRead(t *testing.T) {
	world, srv := newRESTWorld(t, anonIssues()...)
	world.prs[9] = true
	c, ttl := cfg(t, `{"repos":["example/repo"],"rules":[{"repo":"example/repo","issues":[3,9]}]}`)
	refused := func(r Result, err error, want string) bool {
		if err != nil {
			return strings.Contains(err.Error(), want)
		}
		return strings.Contains(strings.Join(r.Unread, "; "), want)
	}
	r, err := Run(context.Background(), NewAnon(srv.URL, srv.Client()), State{}, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0, Children: map[string]string{}})
	if !refused(r, err, "example/repo#9 is a pull request") || strings.Contains(keys(r), "repo-issue-9") || strings.Contains(keys(r), "repo-pr-9") {
		t.Fatalf("a listed pull request: err %v, unread %v, writes %q", err, r.Unread, keys(r))
	}

	world, srv = newRESTWorld(t, anonIssues()...)
	world.status = http.StatusForbidden
	world.left = 1
	c, ttl = cfg(t, anonRule)
	r, err = Run(context.Background(), NewAnon(srv.URL, srv.Client()), State{}, Pass{Reviewers: testRV, Config: c, ClosedTTL: ttl, Now: t0, Children: map[string]string{}})
	if !refused(r, err, "rate limit spent (0 of 60 left)") || keys(r) != "" {
		t.Fatalf("a spent rate limit: err %v, unread %v, writes %q", err, r.Unread, keys(r))
	}

	world, srv = newRESTWorld(t)
	a := NewAnon(srv.URL, srv.Client())
	ctx := context.Background()
	if _, _, err := a.GraphQLPartial(ctx, "{ viewer { login } }"); err != errAnonGraphQL {
		t.Errorf("graphql: %v", err)
	}
	if _, err := a.Mutate(ctx, "mutation {}", nil); err != errAnonWrite {
		t.Errorf("mutate: %v", err)
	}
	if _, err := a.PullHeads(ctx, "example/repo", []int{9}); err != errAnonPRs {
		t.Errorf("ls-refs: %v", err)
	}
	if _, _, err := a.MarksOf(ctx, []Search{{Alias: "s0", Repo: "example/repo"}}, nil); err == nil {
		t.Errorf("a search was answered")
	}
	if len(world.paths) != 0 {
		t.Errorf("requests went out: %v", world.paths)
	}
}

// The newest 30 comments, as GraphQL's comments(last:30) answers them, from the fewest REST pages of 100.
func TestAnonymousLastComments(t *testing.T) {
	for _, total := range []int{0, 1, 30, 100, 105, 130, 229} {
		var cs []Comment
		for i := 1; i <= total; i++ {
			cs = append(cs, cmt(fmt.Sprintf("IC_%08d", i), "someone", strconv.Itoa(i)))
		}
		world, srv := newRESTWorld(t, synthIssue(3, "someone", "", cs...))
		got, err := NewAnon(srv.URL, srv.Client()).lastComments(context.Background(), "example/repo", 3, total)
		if err != nil {
			t.Fatal(err)
		}
		is := issueOfREST(&restIssue{Comments: total}, got)
		var bodies []string
		for _, c := range is.Comments.Nodes {
			bodies = append(bodies, c.Body)
		}
		var want []string
		for i := max(total-29, 1); i <= total; i++ {
			want = append(want, strconv.Itoa(i))
		}
		pages := 0
		if total > 0 {
			pages = 1
			if total > 100 && total%100 < 30 {
				pages = 2
			}
		}
		if strings.Join(bodies, ",") != strings.Join(want, ",") || len(world.paths) != pages || is.Comments.TotalCount != total {
			t.Errorf("total %d: bodies %v, %d request(s) (want %d)", total, bodies, len(world.paths), pages)
		}
	}
}

// Handle builds the anonymous reader for a critic the trusted config made anonymous, refuses a config that asks for
// searches or pull requests before any request, and logs the rate it spent. RED if an anonymous critic reaches gh
// or its search rule is read, or if it needs a forge host configured (the request carries no CredHost).
func TestHandleAnonymousCritic(t *testing.T) {
	world, srv := newRESTWorld(t, anonIssues()...)
	pl := Plugin{Now: func() time.Time { return t0 }, AnonAPI: srv.URL, HTTP: srv.Client()}
	req := func(config string) plugin.Request {
		return plugin.Request{Op: plugin.OpRound, GH: "/nonexistent/gh",
			Critic: model.Critic{Name: "gh-cache", Source: model.SourceGHCache, Host: "github.com", ForgeCred: model.CredAnonymous, Reviewers: testRV},
			Keys:   map[string]json.RawMessage{model.GHCacheConfigKey: json.RawMessage(config)}}
	}
	rep, err := pl.Handle(context.Background(), req(`{"repos":["example/repo"],"rules":[{"repo":"example/repo","author":["someone"]}]}`))
	if err != nil || !strings.Contains(rep.Error, "anonymous: rule 0 asks author") || len(world.paths) != 0 {
		t.Fatalf("a search rule: %v %q, requests %v", err, rep.Error, world.paths)
	}
	rep, err = pl.Handle(context.Background(), req(anonRule))
	if err != nil || rep.Error != "" || len(rep.Forms) != 3 {
		t.Fatalf("round: %v %q, %d forms, log %v", err, rep.Error, len(rep.Forms), rep.Log)
	}
	if !slices.Contains(rep.Log, "gh-cache: anonymous: 4 REST call(s), 56 of 60 left, resets 2026-11-18T11:06:40Z") {
		t.Errorf("log %v", rep.Log)
	}
}
