package ghcache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/forge"
)

const AnonAPI = "https://api.github.com"

const (
	anonListPage     = 100
	anonCommentsPage = 100
	anonMaxBody      = 8 << 20
)

var (
	errAnonGraphQL = errors.New("anonymous: GitHub serves GraphQL only to a signed-in reader")
	errAnonWrite   = errors.New("anonymous: no credential, so no write")
	errAnonPRs     = errors.New("anonymous: pull requests are not read without a credential")
)

type Anon struct {
	API    string
	HTTP   *http.Client
	listed map[string]map[int]*restIssue
	calls  int
	left   int
	limit  int
	reset  time.Time
}

func NewAnon(api string, hc *http.Client) *Anon {
	if api == "" {
		api = AnonAPI
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Anon{API: strings.TrimRight(api, "/"), HTTP: hc, listed: map[string]map[int]*restIssue{}, left: -1}
}

func (a *Anon) GraphQLPartial(context.Context, string) (json.RawMessage, []forge.GQLError, error) {
	return nil, nil, errAnonGraphQL
}

func (a *Anon) Mutate(context.Context, string, map[string]string) (json.RawMessage, error) {
	return nil, errAnonWrite
}

func (a *Anon) PullHeads(context.Context, string, []int) (map[int]string, error) {
	return nil, errAnonPRs
}

func (a *Anon) Spent() forge.Spend { return forge.Spend{All: a.calls, Remaining: -1} }

func (a *Anon) Rate() string {
	if a.left < 0 {
		return fmt.Sprintf("%d REST call(s), rate limit not reported", a.calls)
	}
	return fmt.Sprintf("%d REST call(s), %d of %d left, resets %s", a.calls, a.left, a.limit, a.reset.UTC().Format(time.RFC3339))
}

func AnonymousConfigRefusal(c *Config) error {
	for i, r := range c.Rules {
		var asks []string
		if len(r.Author) > 0 {
			asks = append(asks, "author")
		}
		if len(r.Label) > 0 {
			asks = append(asks, "label")
		}
		if len(r.TitleTag) > 0 {
			asks = append(asks, "title_tag")
		}
		if len(r.PRs) > 0 {
			asks = append(asks, "prs")
		}
		if len(asks) > 0 {
			return fmt.Errorf("anonymous: rule %d asks %s; an anonymous critic reads listed issues only", i, strings.Join(asks, ", "))
		}
	}
	return nil
}

type restUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

func (u *restUser) login() *Login {
	if u == nil {
		return nil
	}
	if u.Type == "Bot" {
		return &Login{Login: strings.TrimSuffix(u.Login, "[bot]")}
	}
	return &Login{Login: u.Login}
}

type restIssue struct {
	NodeID    string    `json:"node_id"`
	Number    int       `json:"number"`
	HTMLURL   string    `json:"html_url"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	UpdatedAt string    `json:"updated_at"`
	CreatedAt string    `json:"created_at"`
	User      *restUser `json:"user"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Comments    int             `json:"comments"`
	PullRequest json.RawMessage `json:"pull_request"`
}

func (is *restIssue) isPR() bool { return len(is.PullRequest) > 0 && string(is.PullRequest) != "null" }

func (is *restIssue) state() string { return strings.ToUpper(is.State) }

type restComment struct {
	NodeID    string    `json:"node_id"`
	User      *restUser `json:"user"`
	Body      string    `json:"body"`
	CreatedAt string    `json:"created_at"`
	UpdatedAt string    `json:"updated_at"`
	HTMLURL   string    `json:"html_url"`
}

func refAlias(ref Ref) string {
	switch {
	case ref.Either:
		return fmt.Sprintf("e%d", ref.N)
	case ref.Issue:
		return fmt.Sprintf("i%d", ref.N)
	}
	return fmt.Sprintf("p%d", ref.N)
}

func (a *Anon) MarksOf(ctx context.Context, searches []Search, refs []Ref) (json.RawMessage, []forge.GQLError, error) {
	if len(searches) > 0 {
		return nil, nil, errors.New("anonymous: no searches without a credential")
	}
	type eitherMark struct {
		Typename  string `json:"__typename"`
		Number    int    `json:"number"`
		UpdatedAt string `json:"updatedAt"`
		IState    string `json:"istate"`
		Comments  struct {
			TotalCount int `json:"totalCount"`
		} `json:"comments"`
	}
	out := map[string]map[string]any{}
	var errs []forge.GQLError
	repos, byRepo := grouped(refs)
	for i, repo := range repos {
		alias := fmt.Sprintf("r%d", i)
		nodes := map[string]any{}
		issues, err := a.issues(ctx, repo, byRepo[repo])
		if err != nil {
			return nil, nil, err
		}
		for _, ref := range byRepo[repo] {
			name := refAlias(ref)
			if !ref.Issue && !ref.Either {
				return nil, nil, fmt.Errorf("%s#%d: %w", repo, ref.N, errAnonPRs)
			}
			is := issues[ref.N]
			if is == nil {
				nodes[name] = nil
				errs = append(errs, forge.GQLError{Type: "NOT_FOUND", Message: "not found", Path: []string{alias, name}})
				continue
			}
			if is.isPR() {
				return nil, nil, fmt.Errorf("%s#%d is a pull request: %w", repo, ref.N, errAnonPRs)
			}
			if ref.Either {
				m := eitherMark{Typename: "Issue", Number: is.Number, UpdatedAt: is.UpdatedAt, IState: is.state()}
				m.Comments.TotalCount = is.Comments
				nodes[name] = m
				continue
			}
			m := IssueMarkNode{Number: is.Number, UpdatedAt: is.UpdatedAt, State: is.state()}
			m.Comments.TotalCount = is.Comments
			nodes[name] = m
		}
		out[alias] = nodes
	}
	b, err := json.Marshal(out)
	return b, errs, err
}

func (a *Anon) DeepOf(ctx context.Context, refs []Ref) (json.RawMessage, []forge.GQLError, error) {
	out := map[string]map[string]any{}
	var errs []forge.GQLError
	repos, byRepo := grouped(refs)
	for i, repo := range repos {
		alias := fmt.Sprintf("r%d", i)
		nodes := map[string]any{}
		for _, ref := range byRepo[repo] {
			name := fmt.Sprintf("i%d", ref.N)
			if !ref.Issue {
				return nil, nil, fmt.Errorf("%s#%d: %w", repo, ref.N, errAnonPRs)
			}
			is := a.listed[repo][ref.N]
			if is == nil {
				got, err := a.issue(ctx, repo, ref.N)
				if err != nil {
					return nil, nil, err
				}
				is = got
			}
			if is == nil {
				nodes[name] = nil
				errs = append(errs, forge.GQLError{Type: "NOT_FOUND", Message: "not found", Path: []string{alias, name}})
				continue
			}
			if is.isPR() {
				return nil, nil, fmt.Errorf("%s#%d is a pull request: %w", repo, ref.N, errAnonPRs)
			}
			cs, err := a.lastComments(ctx, repo, ref.N, is.Comments)
			if err != nil {
				return nil, nil, err
			}
			nodes[name] = issueOfREST(is, cs)
		}
		out[alias] = nodes
	}
	b, err := json.Marshal(out)
	return b, errs, err
}

func issueOfREST(is *restIssue, cs []restComment) *Issue {
	out := &Issue{ID: is.NodeID, Number: is.Number, URL: is.HTMLURL, Title: is.Title, Body: is.Body, State: is.state(),
		UpdatedAt: is.UpdatedAt, CreatedAt: is.CreatedAt, Author: is.User.login()}
	out.Labels.TotalCount = len(is.Labels)
	for _, l := range is.Labels[:min(len(is.Labels), 20)] {
		out.Labels.Nodes = append(out.Labels.Nodes, struct {
			Name string `json:"name"`
		}{l.Name})
	}
	out.Comments.TotalCount = is.Comments
	for _, c := range cs[max(len(cs)-30, 0):] {
		out.Comments.Nodes = append(out.Comments.Nodes, Comment{ID: c.NodeID, Author: c.User.login(), Body: c.Body,
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, URL: c.HTMLURL})
	}
	return out
}

func (a *Anon) issues(ctx context.Context, repo string, refs []Ref) (map[int]*restIssue, error) {
	if a.listed[repo] == nil {
		a.listed[repo] = map[int]*restIssue{}
		if len(refs) > 1 {
			var page []*restIssue
			path := fmt.Sprintf("/repos/%s/issues?state=all&sort=updated&direction=desc&per_page=%d", repo, anonListPage)
			if _, err := a.get(ctx, path, &page); err != nil {
				return nil, err
			}
			for _, is := range page {
				a.listed[repo][is.Number] = is
			}
		}
	}
	got := map[int]*restIssue{}
	for _, ref := range refs {
		if is := a.listed[repo][ref.N]; is != nil {
			got[ref.N] = is
			continue
		}
		is, err := a.issue(ctx, repo, ref.N)
		if err != nil {
			return nil, err
		}
		if is != nil {
			got[ref.N] = is
		}
	}
	return got, nil
}

func (a *Anon) issue(ctx context.Context, repo string, n int) (*restIssue, error) {
	var is restIssue
	found, err := a.get(ctx, fmt.Sprintf("/repos/%s/issues/%d", repo, n), &is)
	if err != nil || !found {
		return nil, err
	}
	if a.listed[repo] == nil {
		a.listed[repo] = map[int]*restIssue{}
	}
	a.listed[repo][n] = &is
	return &is, nil
}

func (a *Anon) lastComments(ctx context.Context, repo string, n, total int) ([]restComment, error) {
	if total <= 0 {
		return nil, nil
	}
	last := (total + anonCommentsPage - 1) / anonCommentsPage
	read := func(page int) ([]restComment, error) {
		var cs []restComment
		_, err := a.get(ctx, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=%d&page=%d", repo, n, anonCommentsPage, page), &cs)
		return cs, err
	}
	cs, err := read(last)
	if err != nil || last == 1 || len(cs) >= 30 {
		return cs, err
	}
	before, err := read(last - 1)
	return append(before, cs...), err
}

func (a *Anon) get(ctx context.Context, path string, into any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.API+path, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ebac")
	a.calls++
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return false, fmt.Errorf("anonymous GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	a.noteRate(resp)
	body, err := io.ReadAll(io.LimitReader(resp.Body, anonMaxBody+1))
	if err != nil {
		return false, fmt.Errorf("anonymous GET %s: %w", path, err)
	}
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return false, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden && a.left == 0:
		return false, fmt.Errorf("anonymous GET %s: rate limit spent (%d of %d left), resets %s", path, a.left, a.limit, a.reset.UTC().Format(time.RFC3339))
	default:
		return false, fmt.Errorf("anonymous GET %s: http %d: %s", path, resp.StatusCode, cut(strings.TrimSpace(string(body)), 200))
	}
	if len(body) > anonMaxBody {
		return false, fmt.Errorf("anonymous GET %s: reply over %d bytes", path, anonMaxBody)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return false, fmt.Errorf("anonymous GET %s: decode: %w", path, err)
	}
	return true, nil
}

func (a *Anon) noteRate(resp *http.Response) {
	if n, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining")); err == nil {
		a.left = n
	}
	if n, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Limit")); err == nil {
		a.limit = n
	}
	if s, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && s > 0 {
		a.reset = time.Unix(s, 0)
	}
}
