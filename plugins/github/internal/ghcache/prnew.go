package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
	"github.com/jack-work/ebac/sdk/prbody"
)

// PR creation from the register (ours.pr_new.<id>): a seat asks for a pull
// request by its slots, never by its body text:
//
//	ours.pr_new.<id> = {repo, base, head, title, draft?, body: {<slot>: value}}
//
// The body is rendered from the repo's schema with the changed paths of
// base...head (refused: sync.alarm.<rule>.pr_new-<id> on the register, nothing
// opened). As for an issue, "creating" is recorded and must land one round
// BEFORE the pull request is opened, so a create whose answer was lost is
// found again (our open pull request from head carrying the request's stamp
// is adopted, never opened twice). The entity form is minted with the slots
// (body) and the enrollment (prbody.enrolled): the PR's body is the
// renderer's from then on; its first render stamps it with the form's id.

// PRCreate is one asked-for pull request's bookkeeping (State.PRNews, by id).
type PRCreate struct {
	Repo   string          `json:"repo"`
	Base   string          `json:"base"`
	Head   string          `json:"head"`
	Title  string          `json:"title,omitempty"`
	Draft  bool            `json:"draft,omitempty"`
	State  string          `json:"state"` // creating | created | refused
	At     time.Time       `json:"at"`
	Req    string          `json:"req"`             // hash of the request it was recorded for
	Body   string          `json:"body,omitempty"`  // as rendered when recorded: what is opened
	Slots  json.RawMessage `json:"slots,omitempty"` // the request's body slots, minted on the form
	PR     int             `json:"pr,omitempty"`
	URL    string          `json:"url,omitempty"`
	Key    string          `json:"key,omitempty"`
	Tries  int             `json:"tries,omitempty"`
	Rule   string          `json:"rule,omitempty"`
	Detail string          `json:"detail,omitempty"`
}

// prNewField is the register alarm field of a pr_new request.
func prNewField(id string) string { return "pr_new-" + id }

// prNewStamp is the form part of a created PR's first stamp (its form has no
// id yet); the first render after the mint stamps the form's id.
func prNewStamp(id string) string { return "new" + id }

type prAsk struct {
	Repo  string          `json:"repo"`
	Base  string          `json:"base"`
	Head  string          `json:"head"`
	Title string          `json:"title"`
	Draft bool            `json:"draft"`
	Body  json.RawMessage `json:"body"`
}

var prNewID = regexp.MustCompile(`^[0-9a-z]{1,24}$`)

// recordPR validates and renders one request.
func (c *creator) recordPR(id string, raw json.RawMessage) *PRCreate {
	cr := &PRCreate{At: c.p.Now.UTC(), Req: hashJSON(raw), State: "refused"}
	refuse := func(rule, detail string) *PRCreate { cr.Rule, cr.Detail = rule, detail; return cr }
	if !prNewID.MatchString(id) {
		return refuse(AlarmUnparseable, "the request id is 1-24 lower-case letters and digits")
	}
	var a prAsk
	if err := json.Unmarshal(raw, &a); err != nil {
		return refuse(AlarmUnparseable, err.Error())
	}
	cr.Repo, cr.Base, cr.Head, cr.Title, cr.Draft, cr.Slots = a.Repo, a.Base, a.Head, strings.TrimSpace(a.Title), a.Draft, a.Body
	if cr.Repo == "" || cr.Base == "" || cr.Head == "" || cr.Title == "" {
		return refuse(AlarmUnparseable, "repo, base, head and title are required")
	}
	if why := c.p.Auth(model.GHEntity{Repo: cr.Repo, Kind: model.KindNewPR}, model.FieldPRCreate); why != "" {
		return refuse("scope", why)
	}
	sc := c.s.schemaFor(cr.Repo)
	if sc == nil {
		return refuse("scope", "no PR body schema for "+cr.Repo+" in the trusted config: no pull request is opened")
	}
	vals, err := pbValues(a.Body)
	if err != nil {
		return refuse(AlarmUnparseable, "body: "+err.Error())
	}
	for key := range vals {
		if sc.Slots[key].Writer == prbody.WriterGenerator {
			return refuse("prbody", key+": written by the evidence generator only")
		}
	}
	body, rule, detail, retry := c.renderPR(id, cr, sc, vals)
	if retry {
		cr.State = "" // not recorded: asked again next round
		return cr
	}
	if rule != "" {
		return refuse(rule, detail)
	}
	if why := c.p.discloses(cr.Title); why != "" {
		return refuse("disclose", why)
	}
	if len(body) > MaxBodyBytes {
		return refuse("too-long", fmt.Sprintf("body of %d bytes: GitHub takes at most %d", len(body), MaxBodyBytes))
	}
	cr.State, cr.Body = "creating", body
	return cr
}

// renderPR renders a request's body over the changed files of base...head
// now: the body, or a refusal (rule, detail), or retry (the files could not
// be listed: nothing decided).
func (c *creator) renderPR(id string, cr *PRCreate, sc *prbody.Schema, vals prbody.Values) (body, rule, detail string, retry bool) {
	cmp, ok := c.s.gh.(interface {
		ComparePaths(ctx context.Context, repo, base, head string) ([]string, bool, error)
	})
	if !ok {
		return "", "scope", "this GitHub access cannot list changed files", false
	}
	paths, more, err := cmp.ComparePaths(c.s.ctx, cr.Repo, cr.Base, cr.Head)
	if err != nil {
		c.s.logf("pr_new %s: changed files of %s...%s: %v (asked again next round)", id, cr.Base, cr.Head, err)
		return "", "", "", true
	}
	if more {
		return "", "prbody", "more than 300 changed files: the sections they decide cannot be computed", false
	}
	body, refs := prbody.Render(sc, prbody.Input{Values: vals, ChangedPaths: paths, Author: c.p.Ours, FormID: prNewStamp(id), MainTemplateSHA: c.s.mainSHA(cr.Repo)})
	if refs != nil {
		var parts []string
		for _, r := range refs {
			parts = append(parts, r.String())
		}
		return "", "prbody", strings.Join(parts, "; "), false
	}
	return body, "", "", false
}

// prs opens the asked-for pull requests; it returns the form writes (minted
// PR forms).
func (c *creator) prs(asks map[string]json.RawMessage) []plugin.FormWrite {
	var out []plugin.FormWrite
	now := c.p.Now.UTC()
	if c.st.PRNews == nil {
		c.st.PRNews = map[string]*PRCreate{}
	}
	for _, id := range unionKeys(asks, c.st.PRNews) {
		raw, asked := asks[id]
		cr := c.st.PRNews[id]
		switch {
		case cr != nil && cr.State == "created":
			if !asked && now.Sub(cr.At) > CreatedTTL {
				delete(c.st.PRNews, id)
				continue
			}
			if _, held := c.p.Children[cr.Key]; !held && c.p.Children != nil && c.room() > 0 {
				out = append(out, c.mintPR(cr))
			}
			c.regSet("pr_new", id, map[string]any{"state": "created", "pr": cr.PR, "url": cr.URL, "form": c.p.Children[cr.Key], "at": cr.At.Format(time.RFC3339)})
			continue
		case cr != nil && cr.State == "creating":
			out = append(out, c.finishPR(id, cr)...)
			continue
		case !asked:
			delete(c.st.PRNews, id)
			continue
		case cr != nil && cr.State == "refused" && cr.Req == hashJSON(raw):
			c.regAlarm(cr.Rule, prNewField(id), map[string]any{"detail": cr.Detail, "at": cr.At.Format(time.RFC3339)})
			continue
		}
		cr = c.recordPR(id, raw)
		switch cr.State {
		case "":
			continue
		case "refused":
			c.st.PRNews[id] = cr
			c.regAlarm(cr.Rule, prNewField(id), map[string]any{"detail": cr.Detail, "at": cr.At.Format(time.RFC3339)})
			c.s.logf("pr_new %s refused: %s: %s", id, cr.Rule, cr.Detail)
			continue
		}
		c.st.PRNews[id] = cr
		// Recorded: GitHub is written the round after this record landed.
		c.regSet("pr_new", id, map[string]any{"state": "creating", "at": cr.At.Format(time.RFC3339)})
	}
	return out
}

// finishPR opens a recorded pull request, or adopts the one a lost answer
// already opened (our open PR from head carrying the request's stamp).
func (c *creator) finishPR(id string, cr *PRCreate) []plugin.FormWrite {
	keep := func() {
		c.regSet("pr_new", id, map[string]any{"state": "creating", "at": cr.At.Format(time.RFC3339)})
	}
	refuse := func(rule, detail string) {
		cr.State, cr.Rule, cr.Detail = "refused", rule, detail
		c.regAlarm(rule, prNewField(id), map[string]any{"detail": detail, "at": c.p.Now.UTC().Format(time.RFC3339)})
	}
	owner, name := splitRepo(cr.Repo)
	q := fmt.Sprintf(`{ r: repository(owner:%q,name:%q){ id pullRequests(headRefName:%q,states:[OPEN],first:20){ nodes{ number url body author{ login } } } } }`, owner, name, cr.Head)
	data, errs, err := c.s.gh.GraphQLPartial(c.s.ctx, q)
	if err != nil || len(errs) > 0 {
		c.s.logf("pr_new %s: listing the open PRs from %s failed (retried next round): %v %v", id, cr.Head, err, errs)
		keep()
		return nil
	}
	var ans struct {
		R *struct {
			ID  string `json:"id"`
			PRs struct {
				Nodes []struct {
					Number int    `json:"number"`
					URL    string `json:"url"`
					Body   string `json:"body"`
					Author *Login `json:"author"`
				} `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"r"`
	}
	if json.Unmarshal(data, &ans) != nil || ans.R == nil || ans.R.ID == "" {
		c.s.logf("pr_new %s: the listing is unreadable (retried next round)", id)
		keep()
		return nil
	}
	sc := c.s.schemaFor(cr.Repo)
	if sc == nil {
		refuse("scope", "no PR body schema for "+cr.Repo)
		return nil
	}
	stamp := prbody.Stamp(sc.SHA(), prNewStamp(id))
	for _, n := range ans.R.PRs.Nodes {
		if strings.Contains(n.Body, stamp) {
			c.s.logf("pr_new %s: adopted #%d (its create's answer was lost)", id, n.Number)
			return c.createdPR(id, cr, n.Number, n.URL)
		}
		if n.Author != nil && strings.EqualFold(n.Author.Login, c.p.Ours) {
			refuse("github", fmt.Sprintf("#%d is already our open pull request from %s: not opened twice", n.Number, cr.Head))
			return nil
		}
	}
	if why := c.p.Auth(model.GHEntity{Repo: cr.Repo, Kind: model.KindNewPR}, model.FieldPRCreate); why != "" {
		refuse("scope", why)
		return nil
	}
	if c.s.writes >= MaxWrites {
		keep()
		return nil
	}
	// The branch may have moved since the record: the body is rendered again
	// over the files it changes now (the request is the same).
	vals, _ := pbValues(cr.Slots)
	body, rule, detail, retry := c.renderPR(id, cr, sc, vals)
	if retry {
		keep()
		return nil
	}
	if rule != "" {
		refuse(rule, detail)
		return nil
	}
	cr.Body = body
	c.s.cur = cr.Repo + "#new"
	draft := "false"
	if cr.Draft {
		draft = "true"
	}
	resp, err := c.s.mutate(createPRMutation(draft), map[string]string{"r": ans.R.ID, "b": cr.Base, "h": cr.Head, "t": cr.Title, "x": cr.Body})
	if err != nil {
		cr.Tries++
		if refusedByGitHub(err) || cr.Tries >= MaxTries {
			refuse("github", cut(err.Error(), 300))
			return nil
		}
		keep()
		return nil
	}
	var made struct {
		Create struct {
			PR struct {
				Number int    `json:"number"`
				URL    string `json:"url"`
			} `json:"pullRequest"`
		} `json:"createPullRequest"`
	}
	if json.Unmarshal(resp, &made) != nil || made.Create.PR.Number == 0 {
		keep() // opened but unreadable: the next round's listing adopts it
		return nil
	}
	return c.createdPR(id, cr, made.Create.PR.Number, made.Create.PR.URL)
}

func createPRMutation(draft string) string {
	return `mutation($r:ID!,$b:String!,$h:String!,$t:String!,$x:String!){ createPullRequest(input:{repositoryId:$r,baseRefName:$b,headRefName:$h,title:$t,body:$x,draft:` + draft + `}){ pullRequest{ number url } } }`
}

// createdPR records PR n as id's, tracks it as ours and mints its form.
func (c *creator) createdPR(id string, cr *PRCreate, n int, url string) []plugin.FormWrite {
	now := c.p.Now.UTC()
	cr.State, cr.PR, cr.URL, cr.Key, cr.At = "created", n, url, ChildKey(cr.Repo, n), now
	c.regSet("pr_new", id, map[string]any{"state": "created", "pr": n, "url": url, "form": c.p.Children[cr.Key], "at": cr.At.Format(time.RFC3339)})
	if c.st.Entities == nil {
		c.st.Entities = map[string]*Entity{}
	}
	if c.st.Entities[cr.Key] == nil {
		c.st.Entities[cr.Key] = &Entity{Repo: cr.Repo, N: n, Tier: "hot", Since: now, Seen: now}
	}
	e := c.st.Entities[cr.Key]
	if e.PB == nil {
		// The body opened is the one agreed: no render until a seat edits it
		// (the first render after the mint stamps the form's id).
		e.PB = &PBState{Base: cr.Slots, Body: hash12(cr.Body), Ours: true}
	}
	if c.st.OurIssues == nil {
		c.st.OurIssues = map[string]Ref{}
	}
	c.st.OurIssues[cr.Key] = Ref{Repo: cr.Repo, N: n}
	if _, held := c.p.Children[cr.Key]; held || c.room() <= 0 {
		return nil
	}
	return []plugin.FormWrite{c.mintPR(cr)}
}

// mintPR is the write that mints a created PR's form: its slots (the PR's
// other keys come with its first deep read). The enrollment is the stamp in
// the body opened, never a form flag: removing the stamp unenrolls it.
func (c *creator) mintPR(cr *PRCreate) plugin.FormWrite {
	c.mints++
	return plugin.FormWrite{Key: cr.Key, Set: map[string]json.RawMessage{"body": cr.Slots}, ExpectAbsent: []string{"body"}}
}

func unionKeys[A, B any](a map[string]A, b map[string]B) []string {
	seen := map[string]bool{}
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	return sortedKeys(seen)
}
