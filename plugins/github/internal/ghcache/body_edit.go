package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"

	praxisstd "github.com/jack-work/ebac/internal/praxis"
	"github.com/jack-work/ebac/sdk/disclose"
	"github.com/jack-work/ebac/sdk/model"
)

// #71aa (11-30 23:50Z): praxis adopt wrote praxis.* on two issue forms and
// GitHub's bodies never changed: praxis keys were rendered only at create,
// no praxis key woke a round and no write path edited an issue body. Now a
// praxis change on an issue the ours login wrote re-renders its body
// (praxis.Render) and writes it, guarded: GitHub's body must still be the
// one the cache last rendered (or, before any, the one it last read);
// otherwise one conflict alarm and no write, until a seat acks it.

// #71dd (12-01): the title is rendered too (praxis.Render title) and written
// with the body in the same updateIssue, read back, under the same write
// field (issue_body); a title edited on GitHub outside praxis since the cache
// read it is its own conflict alarm (sync.alarm.conflict.title), no write.

// PraxisAcked is Entity.PraxisSeen after a seat acks the body conflict: no
// hash of any praxis keys, so the next round renders (never seeds).
const PraxisAcked = "acked"

// FieldBodyAlarm is the alarm field of a body re-render (sync.alarm.<kind>.body).
const FieldBodyAlarm = "body"

// FieldTitleAlarm is the alarm field of a title edited outside praxis (sync.alarm.conflict.title).
const FieldTitleAlarm = "title"

// UpdateIssueMutation sets an issue's title and body in one update.
const UpdateIssueMutation = `mutation($c:ID!,$t:String!,$b:String!){updateIssue(input:{id:$c,title:$t,body:$b}){issue{title body}}}`

// conflictPending: a body or title conflict alarm is raised and not acked.
func conflictPending(e *Entity) bool {
	_, body := e.Alarms[AlarmConflict+"."+FieldBodyAlarm]
	_, title := e.Alarms[AlarmConflict+"."+FieldTitleAlarm]
	return body || title
}

func hasPraxis(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}"
}

// renderPraxisBody renders issue n's body from its form's praxis keys.
func renderPraxisBody(raw json.RawMessage, n int) (string, error) {
	r, err := renderPraxis(raw, n)
	return r.Body, err
}

// renderPraxis renders issue n's title and body from its form's praxis keys.
func renderPraxis(raw json.RawMessage, n int) (praxisstd.Rendered, error) {
	return renderPraxisAt(raw, n, nil)
}

// renderPraxisAt renders with ancestor lookup (#157): the title carries the
// whole path from the root, read from the parent chain. ancestor(n) returns
// issue n's praxis form, false when the cache does not hold it this round.
// A chain the cache cannot walk to its root renders no title (Rendered.Title
// empty): the caller keeps GitHub's title rather than guess a shorter path.
func renderPraxisAt(raw json.RawMessage, n int, ancestor func(int) (json.RawMessage, bool)) (praxisstd.Rendered, error) {
	is, err := praxisIssue(raw)
	if err != nil {
		return praxisstd.Rendered{}, err
	}
	is.Number = n
	whole := true
	if len(is.Path) == 0 && is.Parent != 0 {
		if ancestor == nil {
			whole = false
		} else {
			var chain []praxisstd.Issue
			seen := map[int]bool{n: true}
			for p := is.Parent; p != 0; {
				if seen[p] || len(chain) >= MaxPraxisDepth {
					whole = false // a cycle or an implausibly deep tree: do not guess
					break
				}
				seen[p] = true
				raw, ok := ancestor(p)
				if !ok {
					whole = false
					break
				}
				if !hasPraxis(raw) {
					break // an issue outside praxis heads the chain
				}
				a, err := praxisIssue(raw)
				if err != nil {
					whole = false
					break
				}
				chain = append(chain, a)
				p = a.Parent
			}
			if whole {
				is.Path = praxisstd.AncestorPath(chain)
			}
			if len(chain) > 0 {
				// its own [k-n] and Stack line: chain[0] is the parent read this round (even
				// when the chain above it could not be walked)
				is.PosN = praxisstd.PositionN(is, &chain[0]) // its place; is.N stays its children's range (titlen-b)
			}
		}
	}
	r, err := praxisstd.Render(is, nil)
	if err == nil && !whole {
		r.Title = ""
	}
	return r, err
}

// MaxPraxisDepth bounds the parent chain a title walks.
const MaxPraxisDepth = 16

func praxisIssue(raw json.RawMessage) (praxisstd.Issue, error) {
	var px map[string]any
	if err := json.Unmarshal(raw, &px); err != nil {
		return praxisstd.Issue{}, err
	}
	return praxisstd.FromForm(map[string]any{"praxis": px})
}

// praxisAncestor reads issue n of repo's praxis keys from the cache's forms.
func (s *syncer) praxisAncestor(repo string) func(int) (json.RawMessage, bool) {
	return func(n int) (json.RawMessage, bool) {
		owned, ok := s.p.Owned[IssueKey(repo, n)]
		if !ok {
			return nil, false
		}
		return owned["praxis"], true
	}
}

// praxisBody writes the title and body the issue's praxis keys render, when they moved.
func (s *syncer) praxisBody(k string, e *Entity, pr *PR, G GH, F *GH, fv *formView, out *GH, auth func(string) string) {
	if e.Kind != KindIssue || fv == nil || !hasPraxis(fv.praxisRaw) {
		return
	}
	seen := hash12(string(fv.praxisRaw))
	rd, err := renderPraxisAt(fv.praxisRaw, e.N, s.praxisAncestor(e.Repo))
	body, title := rd.Body, rd.Title
	if err == nil && title == "" {
		// #157: an ancestor's form is not held this round: keep GitHub's title
		// (never a shorter path), re-judged when the praxis keys move
		title = G.Title
	}
	if err != nil {
		s.alarm(k, e, AlarmUnparseable, "praxis", "the praxis keys do not render: "+cut(err.Error(), 200), nil, nil, nil)
		e.PraxisSeen, e.Render = seen, RenderEpoch // judged: not tried again until the praxis keys move
		return
	}
	delete(e.Alarms, AlarmUnparseable+".praxis")
	// Every refusal below records the keys as judged (review B1/N1): nothing
	// is retried, and no deep read is forced, until the praxis keys move or a
	// seat acks the conflict alarm.
	refuse := func(kind, detail string, form, gh any) {
		s.alarm(k, e, kind, FieldBodyAlarm, detail, nil, form, gh)
		e.PraxisSeen, e.Render = seen, RenderEpoch
	}
	// An issue the cache created is seeded in judgeForm (never rewritten for that alone).
	want, wantT, gotT := hash12(body), hash12(title), hash12(G.Title)
	if want == G.Body.Hash && wantT == gotT {
		e.PraxisBody, e.PraxisTitle, e.PraxisSeen, e.Render = want, wantT, seen, RenderEpoch // GitHub has the rendered title and body
		settled(e, FieldBodyAlarm)
		settled(e, FieldTitleAlarm)
		return
	}
	if seen == e.PraxisSeen && e.Render >= RenderEpoch {
		return // the praxis keys did not move since this renderer judged the issue (#71dd2: an older one judges again)
	}
	expect := e.PraxisBody
	if expect == "" && F != nil {
		expect = F.Body.Hash // before any render: the body the cache last read
	}
	expectT := e.PraxisTitle
	if expectT == "" && F != nil && F.Title != "" {
		expectT = hash12(F.Title) // before any title render: the title the cache last read
	}
	// Review r2 B1: both guards are judged every time (a title and a body
	// edited in one read window raise both alarms; neither ack alone writes).
	bodyMoved := expect == "" || G.Body.Hash != expect
	titleMoved := expectT == "" || gotT != expectT
	if bodyMoved {
		s.alarm(k, e, AlarmConflict, FieldBodyAlarm, "the issue body changed on GitHub outside praxis since the cache read it: not re-rendered (ack sync.alarm.conflict.body to render over it)", expect, want, G.Body.Hash)
	}
	if titleMoved {
		s.alarm(k, e, AlarmConflict, FieldTitleAlarm, "the issue title changed on GitHub outside praxis since the cache read it: not re-rendered (ack sync.alarm.conflict.title to render over it)", expectT, wantT, gotT)
	}
	switch {
	case conflictPending(e):
		// Review B1: a conflict raised now or earlier and not acked holds
		// every re-render (the last-read fallbacks follow GitHub once a
		// conflict is read), whatever the praxis keys do.
		s.logf("%s: title and body re-render held: a conflict alarm waits for its ack", k)
		e.PraxisSeen, e.Render = seen, RenderEpoch
		return
	case len(body) > MaxBodyBytes:
		refuse(AlarmWriteRefused, fmt.Sprintf("rendered body of %d bytes: GitHub takes at most %d", len(body), MaxBodyBytes), nil, nil)
		return
	}
	if why := auth(model.FieldIssueBody); why != "" {
		refuse(AlarmWriteRefused, why, nil, nil)
		return
	}
	if why := disclose.Disclosure(title + "\n" + body); why != "" {
		refuse(AlarmWriteRefused, why, nil, nil)
		return
	}
	if s.writes >= MaxWrites {
		s.logf("%s: body re-render waits for the next round (cap %d writes per round)", k, MaxWrites)
		return
	}
	if pr == nil || pr.ID == "" {
		s.logf("%s: no node id read: body re-render waits", k)
		return
	}
	data, err := s.mutate(UpdateIssueMutation, map[string]string{"c": pr.ID, "t": title, "b": body})
	if err != nil {
		if refusedByGitHub(err) || retry(e, FieldBodyAlarm) {
			refuse(AlarmWriteRefused, "GitHub refused the body edit: "+cut(err.Error(), 200), nil, nil)
		} else {
			s.logf("%s: body edit failed: %v (retried next round)", k, err)
		}
		return
	}
	var ans struct {
		UpdateIssue struct {
			Issue struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"issue"`
		} `json:"updateIssue"`
	}
	if json.Unmarshal(data, &ans) != nil || ans.UpdateIssue.Issue.Body != body {
		refuse(AlarmWriteRefused, "the body read back from GitHub is not the one written", want, hash12(ans.UpdateIssue.Issue.Body))
		return
	}
	if ans.UpdateIssue.Issue.Title != title {
		refuse(AlarmWriteRefused, "the title read back from GitHub is not the one written", wantT, hash12(ans.UpdateIssue.Issue.Title))
		return
	}
	out.Body = Sections(body)
	out.Title = title
	e.PraxisBody, e.PraxisTitle, e.PraxisSeen, e.Render = want, wantT, seen, RenderEpoch
	settled(e, FieldBodyAlarm)
	settled(e, FieldTitleAlarm)
	s.logf("%s: title and body re-rendered from praxis (%d bytes)", k, len(body))
}
