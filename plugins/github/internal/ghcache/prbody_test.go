package ghcache

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/prbody"
)

// The PR body renderer and pull request creation (#92 P2). Synthesized fixtures only: repo example/repo,
// login "ours", a five-line template.

const pbTemplate = "## Summary\n\n<!-- what changed -->\n\nRisk: <!-- the hazard -->\n\n## Proof\n\nProof: <!-- the job -->\n\n- [ ] N/A: no code\n"

// pbSchema cuts the test template into its schema (the markers and their orig).
func pbSchema(t *testing.T) json.RawMessage {
	t.Helper()
	text := strings.NewReplacer("<!-- what changed -->", "{{slot:summary}}", "<!-- the hazard -->", "{{slot:risk}}",
		"<!-- the job -->", "{{slot:proof}}", "- [ ] N/A", "- {{box:na}} N/A").Replace(pbTemplate)
	s := map[string]any{
		"repo": "example/repo", "template_path": ".github/PULL_REQUEST_TEMPLATE.md", "template_sha": prbody.GitBlobSHA([]byte(pbTemplate)),
		"text": text, "conditions": map[string][]string{"touches_code": {"src/**"}},
		"slots": map[string]any{
			"summary": map[string]any{"type": "bullets", "orig": "<!-- what changed -->", "required": "always", "min": 1, "max": 2, "section": "## Summary"},
			"risk":    map[string]any{"type": "line", "orig": "<!-- the hazard -->", "required": "always", "rule": "risk", "label": "Risk:"},
			"proof":   map[string]any{"type": "line", "orig": "<!-- the job -->", "rule": "proof_of_build", "writer": "generator", "label": "Proof:"},
			"na":      map[string]any{"type": "box", "orig": "[ ]", "box": "computed_not:touches_code", "match": "N/A"},
		},
	}
	raw := mustJSON(s)
	if _, err := prbody.Load(raw); err != nil {
		t.Fatalf("the test schema does not load: %v", err)
	}
	return raw
}

type pbPR struct {
	number int
	body   string
	author string
}

type pbGH struct {
	t         *testing.T
	body      string // the PR's body on GitHub
	author    string
	paths     []string
	more      bool
	reads     int
	onRead    func()
	mutations []string
	failMut   error
	back      *string // the body the edit's answer reads back (nil: the one written)
	// creation
	open     []pbPR // our open PRs from the asked head
	compare  []string
	cmpErr   error
	created  int
	createOK bool
	// drift and import (drift_test.go)
	bodies    map[string]string // body by PR number (default body)
	blob      string
	blobErr   error
	blobReads int
}

var prNumberRe = regexp.MustCompile(`pullRequest\(number:(\d+)\)`)

func (f *pbGH) TemplateBlob(_ context.Context, repo, path string) (string, error) {
	f.blobReads++
	return f.blob, f.blobErr
}

func (f *pbGH) GraphQLPartial(_ context.Context, q string) (json.RawMessage, []forge.GQLError, error) {
	f.reads++
	if f.onRead != nil {
		f.onRead()
		f.onRead = nil
	}
	if strings.Contains(q, "pullRequests(headRefName:") {
		var nodes []any
		for _, p := range f.open {
			nodes = append(nodes, map[string]any{"number": p.number, "url": fmt.Sprintf("https://example.test/pr/%d", p.number), "body": p.body, "author": map[string]any{"login": p.author}})
		}
		return mustJSON(map[string]any{"r": map[string]any{"id": "R_1", "pullRequests": map[string]any{"nodes": nodes}}}), nil, nil
	}
	m := prNumberRe.FindStringSubmatch(q)
	if m == nil {
		f.t.Fatalf("an unexpected read: %s", q)
	}
	body := f.body
	if b, ok := f.bodies[m[1]]; ok {
		body = b
	}
	var files []any
	for _, p := range f.paths {
		files = append(files, map[string]any{"path": p})
	}
	total := len(f.paths)
	if f.more {
		total += MaxPRFiles
	}
	return mustJSON(map[string]any{"r": map[string]any{"pullRequest": map[string]any{"id": "PR_7", "body": body, "author": map[string]any{"login": f.author},
		"files": map[string]any{"totalCount": total, "nodes": files}}}}), nil, nil
}

func (f *pbGH) PullHeads(context.Context, string, []int) (map[int]string, error) { return nil, nil }

func (f *pbGH) Mutate(_ context.Context, q string, vars map[string]string) (json.RawMessage, error) {
	f.mutations = append(f.mutations, mutationName(q))
	if f.failMut != nil {
		return nil, f.failMut
	}
	if strings.Contains(q, "createPullRequest") {
		f.created++
		f.body = vars["x"]
		if !f.createOK {
			return json.RawMessage(`{}`), nil
		}
		return mustJSON(map[string]any{"createPullRequest": map[string]any{"pullRequest": map[string]any{"number": 42, "url": "https://example.test/pr/42"}}}), nil
	}
	if vars["p"] != "PR_7" {
		f.t.Fatalf("an edit of another PR: %v", vars)
	}
	f.body = vars["b"]
	back := f.body
	if f.back != nil {
		back = *f.back
	}
	return mustJSON(map[string]any{"updatePullRequest": map[string]any{"pullRequest": map[string]any{"body": back}}}), nil
}

func (f *pbGH) ComparePaths(_ context.Context, repo, base, head string) ([]string, bool, error) {
	return f.compare, false, f.cmpErr
}

var pbT0 = time.Unix(1794000000, 0).UTC()

type pbRig struct {
	t      *testing.T
	gh     *pbGH
	e      *Entity
	now    time.Time
	fields []string
	logs   []string
	rewake map[string]time.Time
	edits  map[string]int
	schema json.RawMessage
	flag   json.RawMessage // the prbody key the last round set
	g      GH              // the deep read's GH the renderer sees (the evidence generator's checks)
	writes int             // the round's body writes already spent (MaxWrites defers)
}

func newPBRig(t *testing.T, ghBody string) *pbRig {
	return &pbRig{t: t, gh: &pbGH{t: t, body: ghBody, author: "ours", paths: []string{"src/a.go"}}, e: &Entity{Repo: "example/repo", N: 7},
		now: pbT0, fields: []string{model.FieldPRBody, model.FieldPRCreate}, schema: pbSchema(t)}
}

func (r *pbRig) syncer() *syncer {
	return &syncer{ctx: context.Background(), gh: r.gh, now: r.now, logf: func(f string, a ...any) { r.logs = append(r.logs, fmt.Sprintf(f, a...)) },
		children: map[string]string{"k": "@form1"}, pbEdits: map[string]int{}, writes: r.writes,
		p: Pass{Reviewers: testRV, Config: &Config{}, Ours: "ours", Maintainer: "@maint", Now: r.now, Schemas: map[string]json.RawMessage{"example/repo": r.schema},
			Auth: func(e model.GHEntity, field string) string {
				w := &model.Critic{Write: true, GHWrite: &model.GHWrite{Scope: model.GHScope{Repos: []string{"example/repo"}, Authors: []string{"ours"}}, Fields: r.fields, Ours: "ours"}}
				return model.AuthorizeGHWrite(w, e, field)
			}}}
}

// round runs the renderer once with the form's body (nil: absent) and enrollment (nil: unset); it
// returns the body key set on the form (nil: none).
func (r *pbRig) round(body prbody.Values, enrolled *bool) json.RawMessage {
	r.t.Helper()
	owned := map[string]json.RawMessage{"target-aria": json.RawMessage(`"aria-1"`)}
	if body != nil {
		owned["body"] = mustJSON(body)
	}
	if enrolled != nil {
		owned["prbody"] = mustJSON(map[string]bool{"enrolled": *enrolled})
	}
	s := r.syncer()
	out := s.prbody("k", r.e, &PR{ID: "PR_7", Number: 7, Body: r.gh.body, Author: &Login{Login: "ours"}}, r.g, readForm(owned))
	r.rewake, r.edits, r.flag = s.rewakes, s.pbEdits, out.prbody
	return out.body
}

// enrol enrolls by the form's flag and lands the read of GitHub's body into the form.
func (r *pbRig) enrol() {
	r.t.Helper()
	r.round(nil, yes())
	r.round(oldValues, yes())
	if r.e.PB == nil || string(r.e.PB.Base) != string(mustJSON(oldValues)) {
		r.t.Fatalf("not enrolled: %+v", r.e.PB)
	}
}

func (r *pbRig) stamp() string {
	sc, err := prbody.Load(r.schema)
	if err != nil {
		r.t.Fatal(err)
	}
	return prbody.Stamp(sc.SHA(), "@form1")
}

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

func alarms(e *Entity) []string { return sortedKeys(e.Alarms) }

const ghOld = "## Summary\n\n- old change\n\nRisk: none - old\n\n## Proof\n\nProof: <!-- the job -->\n\n- [ ] N/A: no code\n"

var oldValues = prbody.Values{"summary": []string{"old change"}, "risk": "none - old", "na": false}

func jsonEq(t *testing.T, got json.RawMessage, want any) {
	t.Helper()
	if string(got) != string(mustJSON(want)) {
		t.Fatalf("got %s\nwant %s", got, mustJSON(want))
	}
}

// Enrolled by a seat (prbody.enrolled) with no slots on the form: the body on GitHub is read into it.
func TestPBEnrollingReadsTheBodyOnGitHubIntoTheForm(t *testing.T) {
	r := newPBRig(t, ghOld)
	set := r.round(nil, yes())
	jsonEq(t, set, oldValues)
	if r.e.PB == nil || r.e.PB.Base != nil || string(r.e.PB.Pull) != string(mustJSON(oldValues)) || r.e.PB.PullBody != hash12(ghOld) {
		t.Fatalf("state %+v", r.e.PB)
	}
	if len(r.gh.mutations) != 0 || r.gh.reads != 0 {
		t.Fatalf("GitHub touched: %v, %d reads", r.gh.mutations, r.gh.reads)
	}
}

// Unenrolled (no stamp, no flag): never read, rendered or written.
func TestPBAnUnenrolledPRIsLeftAlone(t *testing.T) {
	r := newPBRig(t, ghOld)
	if set := r.round(prbody.Values{"risk": "none - new"}, nil); set != nil {
		t.Fatalf("set %s", set)
	}
	if r.e.PB != nil || len(r.gh.mutations) != 0 || r.gh.reads != 0 {
		t.Fatalf("state %+v, %v, %d reads", r.e.PB, r.gh.mutations, r.gh.reads)
	}
}

// The stamp (or the enroll line) in the body on GitHub enrolls it.
func TestPBTheEnrollLineEnrolls(t *testing.T) {
	r := newPBRig(t, ghOld+"\n<!-- prbody:enroll -->\n")
	set := r.round(nil, nil)
	jsonEq(t, set, oldValues)
}

// A seat's edit settles PBSettle, then is rendered and written once, stamped with the form.
func TestPBASettledEditIsRenderedAndWrittenOnce(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.enrol()
	edit := prbody.Values{"summary": []string{"a change"}, "risk": "none - internal", "na": false}
	if set := r.round(edit, yes()); set != nil || len(r.gh.mutations) != 0 {
		t.Fatalf("written before it settled: %s %v", set, r.gh.mutations)
	}
	if at := r.rewake["k"]; !at.Equal(pbT0.Add(PBSettle)) {
		t.Fatalf("rewake %v", r.rewake)
	}
	r.now = pbT0.Add(10 * time.Second) // the same edit, not rested PBSettle yet
	if r.round(edit, yes()); len(r.gh.mutations) != 0 || !r.rewake["k"].Equal(pbT0.Add(PBSettle)) {
		t.Fatalf("written before it rested: %v rewake %v", r.gh.mutations, r.rewake)
	}
	r.now = pbT0.Add(PBSettle)
	r.round(edit, yes())
	want := "## Summary\n\n- a change\n\nRisk: none - internal\n\n## Proof\n\nProof: <!-- the job -->\n\n- [ ] N/A: no code\n\n" + r.stamp() + "\n"
	if !reflect.DeepEqual(r.gh.mutations, []string{"updatePullRequest"}) || r.gh.body != want {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
	if string(r.e.PB.Base) != string(mustJSON(edit)) || r.e.PB.Body != hash12(want) || len(r.e.PB.Edits) != 1 || r.edits["aria-1"] != 1 {
		t.Fatalf("state %+v edits %v", r.e.PB, r.edits)
	}
	r.now = pbT0.Add(2 * PBSettle)
	r.round(edit, yes())
	if len(r.gh.mutations) != 1 {
		t.Fatalf("written again: %v", r.gh.mutations)
	}
}

// An edit that moves again before it settles waits for the new value.
func TestPBAnEditThatMovesAgainWaits(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.enrol()
	r.round(prbody.Values{"summary": []string{"one"}, "risk": "none - a", "na": false}, yes())
	r.now = pbT0.Add(PBSettle)
	r.round(prbody.Values{"summary": []string{"two"}, "risk": "none - a", "na": false}, yes())
	if len(r.gh.mutations) != 0 || !r.rewake["k"].Equal(pbT0.Add(2*PBSettle)) {
		t.Fatalf("mutations %v rewake %v", r.gh.mutations, r.rewake)
	}
}

func settledRig(t *testing.T) (*pbRig, prbody.Values) {
	r := newPBRig(t, ghOld)
	r.enrol()
	return r, prbody.Values{"summary": []string{"a change"}, "risk": "none - internal", "na": false}
}

// settleThen runs the two rounds of a settled edit.
func (r *pbRig) settleThen(v prbody.Values) json.RawMessage {
	r.round(v, yes())
	r.now = r.now.Add(PBSettle)
	return r.round(v, yes())
}

// A form the schema refuses is never written: one alarm per slot.
func TestPBARefusedRenderNamesEachSlot(t *testing.T) {
	r, v := settledRig(t)
	v["risk"] = "smaller now"
	r.settleThen(v)
	if len(r.gh.mutations) != 0 {
		t.Fatalf("written: %v", r.gh.mutations)
	}
	if got := alarms(r.e); !reflect.DeepEqual(got, []string{"write-refused.prbody-risk"}) {
		t.Fatalf("alarms %v", got)
	}
	if a := r.e.Alarms["write-refused.prbody-risk"]; a.Detail != "neither none with its reason nor an area with BEFORE and AFTER" {
		t.Fatalf("detail %q", a.Detail)
	}
}

// An edit made on GitHub while the form is at its base is read into the form.
func TestPBAnEditOnGitHubIsReadIntoTheForm(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.enrol()
	r.gh.body = strings.Replace(ghOld, "none - old", "none - edited on GitHub", 1)
	set := r.round(oldValues, yes())
	jsonEq(t, set, prbody.Values{"summary": []string{"old change"}, "risk": "none - edited on GitHub", "na": false})
	if len(r.gh.mutations) != 0 {
		t.Fatalf("written: %v", r.gh.mutations)
	}
}

// Both moved: GitHub's body stands, a conflict alarm, nothing written.
func TestPBBothMovedIsAConflict(t *testing.T) {
	r, v := settledRig(t)
	r.gh.body = strings.Replace(ghOld, "none - old", "none - edited on GitHub", 1)
	if set := r.round(v, yes()); set != nil {
		t.Fatalf("set %s", set)
	}
	if got := alarms(r.e); !reflect.DeepEqual(got, []string{"conflict.prbody"}) || len(r.gh.mutations) != 0 {
		t.Fatalf("alarms %v mutations %v", got, r.gh.mutations)
	}
}

// A seat's write to a generator slot is set back on the form; the rest renders.
func TestPBASeatWriteToAnEvidenceSlotIsSetBack(t *testing.T) {
	r, v := settledRig(t)
	v["proof"] = "run 1234567 at abc1234"
	set := r.settleThen(v)
	delete(v, "proof")
	jsonEq(t, set, v)
	if _, up := r.e.Alarms["write-refused.prbody-proof"]; !up || len(r.gh.mutations) != 1 {
		t.Fatalf("alarms %v mutations %v", alarms(r.e), r.gh.mutations)
	}
}

// pr_body not in the trusted write fields: refused, nothing read or written.
func TestPBWithoutTheFieldNothingIsWritten(t *testing.T) {
	r, v := settledRig(t)
	r.fields = []string{model.FieldLabels}
	r.settleThen(v)
	if got := alarms(r.e); !reflect.DeepEqual(got, []string{"write-refused.prbody"}) || len(r.gh.mutations) != 0 || r.gh.reads != 0 {
		t.Fatalf("alarms %v mutations %v reads %d", got, r.gh.mutations, r.gh.reads)
	}
	if d := r.e.Alarms["write-refused.prbody"].Detail; d != "field pr_body is not in the trusted write_fields" {
		t.Fatalf("detail %q", d)
	}
}

// PBLoopMax writes in an hour stop the renderer until the alarm is acked.
func TestPBARenderLoopStopsUntilAcked(t *testing.T) {
	r, v := settledRig(t)
	for i := 0; i < PBLoopMax; i++ {
		r.e.PB.Edits = append(r.e.PB.Edits, pbT0.Add(-time.Duration(i)*time.Minute))
	}
	r.settleThen(v)
	if got := alarms(r.e); !reflect.DeepEqual(got, []string{"render-loop.prbody"}) || len(r.gh.mutations) != 0 || !r.e.PB.Loop {
		t.Fatalf("alarms %v mutations %v", got, r.gh.mutations)
	}
	r.e.PB.Edits = nil // an hour on: the bound alone would allow a write, the alarm still stands
	r.round(v, yes())
	if len(r.gh.mutations) != 0 {
		t.Fatalf("written while the loop alarm stands: %v", r.gh.mutations)
	}
	delete(r.e.Alarms, "render-loop.prbody") // the seat's ack
	r.e.PB.Edits = nil
	r.round(v, yes())
	if len(r.gh.mutations) != 1 || r.e.PB.Loop {
		t.Fatalf("after the ack: %v loop %v", r.gh.mutations, r.e.PB.Loop)
	}
}

// The body moved on GitHub between the deep read and the write: not written, asked again.
func TestPBABodyMovedBeforeTheWriteIsNotOverwritten(t *testing.T) {
	r, v := settledRig(t)
	r.round(v, yes())
	r.now = r.now.Add(PBSettle)
	r.gh.onRead = func() { r.gh.body = "edited meanwhile" }
	r.round(v, yes())
	if len(r.gh.mutations) != 0 || !r.rewake["k"].Equal(r.now.Add(PBSettle)) {
		t.Fatalf("mutations %v rewake %v", r.gh.mutations, r.rewake)
	}
}

// A body read back after the edit that is not the one written is an alarm.
func TestPBAReadBackThatDiffersIsAnAlarm(t *testing.T) {
	r, v := settledRig(t)
	other := "something else"
	r.gh.back = &other
	r.settleThen(v)
	if got := alarms(r.e); !reflect.DeepEqual(got, []string{"write-refused.prbody"}) || r.e.PB.Body != hash12(other) || len(r.e.PB.Edits) != 1 || r.edits["aria-1"] != 1 {
		t.Fatalf("alarms %v state %+v edits %v", got, r.e.PB, r.edits)
	}
}

// More changed files than read: the conditions are unknown, nothing is rendered.
func TestPBTooManyFilesIsNotRendered(t *testing.T) {
	r, v := settledRig(t)
	r.gh.more = true
	r.settleThen(v)
	if got := alarms(r.e); !reflect.DeepEqual(got, []string{"write-refused.prbody"}) || len(r.gh.mutations) != 0 {
		t.Fatalf("alarms %v mutations %v", got, r.gh.mutations)
	}
}

// prbody.enrolled=false unenrolls: the state and the renderer's alarms go.
func TestPBUnenrollingDropsTheState(t *testing.T) {
	r, v := settledRig(t)
	v["risk"] = "smaller now"
	r.settleThen(v)
	r.round(v, no())
	if r.e.PB != nil || len(r.e.Alarms) != 0 {
		t.Fatalf("state %+v alarms %v", r.e.PB, alarms(r.e))
	}
}

// A body stamped with a create's id is stamped again with the form's, at once (no settle, no seat edit).
func TestPBACreatedBodyIsRestampedWithItsForm(t *testing.T) {
	sc, _ := prbody.Load(pbSchema(t))
	vals := prbody.Values{"summary": []string{"a change"}, "risk": "none - internal", "na": false}
	created, refs := prbody.Render(sc, prbody.Input{Values: vals, ChangedPaths: []string{"src/a.go"}, FormID: prNewStamp("p1")})
	if refs != nil {
		t.Fatal(refs)
	}
	r := newPBRig(t, created)
	r.e.PB = &PBState{Base: mustJSON(vals), Body: hash12(created)}
	r.round(vals, yes())
	if len(r.gh.mutations) != 1 || !strings.HasSuffix(r.gh.body, r.stamp()+"\n") {
		t.Fatalf("mutations %v body tail %q", r.gh.mutations, r.gh.body[len(r.gh.body)-60:])
	}
}

// #92i: the stamp names its form by token (sha256(form id)[:12]): a body stamped with THIS form's
// token is not stamped again; one stamped with another form's token is, at once.
func TestPBTheStampTokenDecidesTheRestamp(t *testing.T) {
	sc, _ := prbody.Load(pbSchema(t))
	vals := prbody.Values{"summary": []string{"a change"}, "risk": "none - internal", "na": false}
	plain, refs := prbody.Render(sc, prbody.Input{Values: vals, ChangedPaths: []string{"src/a.go"}})
	if refs != nil {
		t.Fatal(refs)
	}
	for _, c := range []struct {
		token string
		want  int
	}{{"43e73a55e06e", 0}, {"79f1598b6e98", 1}} { // sha256("@form1")[:12] = this rig's form; sha256("newp1")[:12] = a create's
		body := strings.TrimRight(plain, "\n") + "\n\n<!-- prbody:" + sc.SHA() + ":" + c.token + " -->\n"
		r := newPBRig(t, body)
		r.e.PB = &PBState{Base: mustJSON(vals), Body: hash12(body)}
		r.round(vals, yes())
		if len(r.gh.mutations) != c.want || c.want == 1 && !strings.HasSuffix(r.gh.body, "<!-- prbody:"+sc.SHA()+":43e73a55e06e -->\n") {
			t.Fatalf("token %s: mutations %v body tail %q", c.token, r.gh.mutations, r.gh.body[len(r.gh.body)-60:])
		}
	}
	// This form's own token is no restamp: no seat edited a slot, so the PR is not even read for a
	// render. A token compared with the raw form id would restamp it every round: a write-time read
	// of the PR (and a render) each round for every enrolled PR, though the bytes come out the same.
	body := strings.TrimRight(plain, "\n") + "\n\n<!-- prbody:" + sc.SHA() + ":43e73a55e06e -->\n"
	r := newPBRig(t, body)
	r.e.PB = &PBState{Base: mustJSON(vals), Body: hash12(body)}
	r.round(vals, yes())
	if r.gh.reads != 0 || len(r.gh.mutations) != 0 {
		t.Fatalf("own token: reads %d mutations %v, want 0 and none", r.gh.reads, r.gh.mutations)
	}
}

// --- creation (ours.pr_new) ---

type prRig struct {
	t      *testing.T
	gh     *pbGH
	st     *State
	fields []string
	logs   []string
}

func newPRRig(t *testing.T) *prRig {
	return &prRig{t: t, gh: &pbGH{t: t, author: "ours", compare: []string{"src/a.go"}, createOK: true}, st: &State{},
		fields: []string{model.FieldPRBody, model.FieldPRCreate}}
}

// round runs the creator once; it returns its form writes and the register's sync key.
func (r *prRig) round(asks map[string]any) ([]map[string]json.RawMessage, map[string]any) {
	r.t.Helper()
	rr := &pbRig{t: r.t, gh: r.gh, now: pbT0, fields: r.fields, schema: pbSchema(r.t)}
	s := rr.syncer()
	s.logf = func(f string, a ...any) { r.logs = append(r.logs, fmt.Sprintf(f, a...)) }
	c := &creator{s: s, st: r.st, p: s.p, reg: map[string]any{}}
	raw := map[string]json.RawMessage{}
	for id, a := range asks {
		raw[id] = mustJSON(a)
	}
	var sets []map[string]json.RawMessage
	for _, fw := range c.prs(raw) {
		if fw.Key != ChildKey("example/repo", 42) {
			r.t.Fatalf("a write of %s", fw.Key)
		}
		sets = append(sets, fw.Set)
	}
	return sets, c.reg
}

func prAskBody() map[string]any {
	return map[string]any{"repo": "example/repo", "base": "main", "head": "work/x", "title": "a change",
		"body": map[string]any{"summary": []string{"a change"}, "risk": "none - internal"}}
}

func regEntry(reg map[string]any, group, id string) map[string]any {
	g, _ := reg[group].(map[string]any)
	v, _ := g[id].(map[string]any)
	return v
}

// Recorded one round, opened the next with the rendered body; the form minted with the slots, enrolled.
func TestPRNewIsRecordedThenOpenedAndMinted(t *testing.T) {
	r := newPRRig(t)
	sets, reg := r.round(map[string]any{"p1": prAskBody()})
	if len(sets) != 0 || len(r.gh.mutations) != 0 || regEntry(reg, "pr_new", "p1")["state"] != "creating" {
		t.Fatalf("first round: sets %v mutations %v reg %v", sets, r.gh.mutations, reg)
	}
	sets, reg = r.round(map[string]any{"p1": prAskBody()})
	sc, _ := prbody.Load(pbSchema(t))
	want := "## Summary\n\n- a change\n\nRisk: none - internal\n\n## Proof\n\nProof: <!-- the job -->\n\n- [ ] N/A: no code\n\n" + prbody.Stamp(sc.SHA(), "newp1") + "\n"
	if !reflect.DeepEqual(r.gh.mutations, []string{"createPullRequest"}) || r.gh.body != want {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
	if e := regEntry(reg, "pr_new", "p1"); e["state"] != "created" || e["pr"] != 42 {
		t.Fatalf("reg %v", reg)
	}
	if len(sets) != 1 || sets[0]["prbody"] != nil || string(sets[0]["body"]) != string(mustJSON(prAskBody()["body"])) {
		t.Fatalf("mint %v", sets)
	}
	k := ChildKey("example/repo", 42)
	if r.st.Entities[k] == nil || r.st.OurIssues[k] != (Ref{Repo: "example/repo", N: 42}) || r.st.Entities[k].PB.Body != hash12(want) {
		t.Fatalf("entity %+v ours %v", r.st.Entities[k], r.st.OurIssues)
	}
}

// A request the schema refuses opens nothing: the register names it.
func TestPRNewARefusedRenderOpensNothing(t *testing.T) {
	r := newPRRig(t)
	a := prAskBody()
	a["body"] = map[string]any{"summary": []string{"a change"}}
	_, reg := r.round(map[string]any{"p1": a})
	al, _ := reg["alarm"].(map[string]any)
	pb, _ := al["prbody"].(map[string]any)
	e, _ := pb["pr_new-p1"].(map[string]any)
	if e["detail"] != "risk: required" || len(r.gh.mutations) != 0 {
		t.Fatalf("reg %v mutations %v", reg, r.gh.mutations)
	}
}

// A lost answer: our open PR from head carrying the request's stamp is adopted, never opened twice.
func TestPRNewALostAnswerIsAdopted(t *testing.T) {
	r := newPRRig(t)
	r.round(map[string]any{"p1": prAskBody()})
	sc, _ := prbody.Load(pbSchema(t))
	r.gh.open = []pbPR{{number: 42, body: "x\n" + prbody.Stamp(sc.SHA(), "newp1") + "\n", author: "ours"}}
	_, reg := r.round(map[string]any{"p1": prAskBody()})
	if len(r.gh.mutations) != 0 || regEntry(reg, "pr_new", "p1")["state"] != "created" {
		t.Fatalf("mutations %v reg %v", r.gh.mutations, reg)
	}
}

// Our open PR from head without the stamp: refused, not opened twice.
func TestPRNewOurOpenPRFromHeadIsNotOpenedTwice(t *testing.T) {
	r := newPRRig(t)
	r.round(map[string]any{"p1": prAskBody()})
	r.gh.open = []pbPR{{number: 41, body: "by hand", author: "ours"}}
	r.round(map[string]any{"p1": prAskBody()})
	if len(r.gh.mutations) != 0 || r.st.PRNews["p1"].State != "refused" || r.st.PRNews["p1"].Detail != "#41 is already our open pull request from work/x: not opened twice" {
		t.Fatalf("mutations %v state %+v", r.gh.mutations, r.st.PRNews["p1"])
	}
}

// pr_create not granted: refused at the record.
func TestPRNewWithoutTheFieldOpensNothing(t *testing.T) {
	r := newPRRig(t)
	r.fields = []string{model.FieldPRBody}
	r.round(map[string]any{"p1": prAskBody()})
	if c := r.st.PRNews["p1"]; c.State != "refused" || c.Rule != "scope" || c.Detail != "field pr_create is not in the trusted write_fields" {
		t.Fatalf("state %+v", c)
	}
}

// An evidence slot in a request is refused: only the generator writes it.
func TestPRNewAnEvidenceSlotInARequestIsRefused(t *testing.T) {
	r := newPRRig(t)
	a := prAskBody()
	a["body"].(map[string]any)["proof"] = "run 1234567 at abc1234"
	r.round(map[string]any{"p1": a})
	if c := r.st.PRNews["p1"]; c.State != "refused" || c.Detail != "proof: written by the evidence generator only" {
		t.Fatalf("state %+v", c)
	}
}

// The changed files cannot be listed: not recorded, asked again next round.
func TestPRNewACompareFailureIsRetried(t *testing.T) {
	r := newPRRig(t)
	r.gh.cmpErr = fmt.Errorf("HTTP 502")
	_, reg := r.round(map[string]any{"p1": prAskBody()})
	if r.st.PRNews["p1"] != nil || reg["pr_new"] != nil {
		t.Fatalf("state %+v reg %v", r.st.PRNews["p1"], reg)
	}
}

// A form asking for a body write is read deep in its wake round (Run's 4b). RED if any row flips.
func TestPBPendingAsksForTheDeepRead(t *testing.T) {
	base := mustJSON(oldValues)
	form := func(body string, enrolled *bool) *formView {
		owned := map[string]json.RawMessage{}
		if body != "" {
			owned["body"] = json.RawMessage(body)
		}
		if enrolled != nil {
			owned["prbody"] = mustJSON(map[string]bool{"enrolled": *enrolled})
		}
		return readForm(owned)
	}
	edited := string(mustJSON(prbody.Values{"summary": []string{"new"}, "risk": "none - old", "na": false}))
	for _, c := range []struct {
		name string
		fv   *formView
		e    *Entity
		want bool
	}{
		{"enrolled by a seat, not yet read", form("", yes()), &Entity{}, true},
		{"nothing set", form("", nil), &Entity{}, false},
		{"unenrolled by a seat", form(string(base), no()), &Entity{PB: &PBState{Base: base}}, true},
		{"the form at its base", form(string(base), yes()), &Entity{PB: &PBState{Base: base}}, false},
		{"a seat's edit", form(edited, yes()), &Entity{PB: &PBState{Base: base}}, true},
		{"body not a map", form(`"text"`, yes()), &Entity{PB: &PBState{Base: base}}, true},
		{"no body on the form", form("", yes()), &Entity{PB: &PBState{Base: base}}, false},
		{"an issue", form("", yes()), &Entity{Kind: KindIssue}, false},
		{"no form", nil, &Entity{}, false},
		{"a repo with no schema: nothing renders (#162)", form("", yes()), &Entity{Repo: "other/repo"}, false},
		{"closed, enrolled with slots, no PB state (#162)", form(string(base), yes()), &Entity{State: "CLOSED"}, false},
		{"merged, a seat's edit", form(edited, yes()), &Entity{State: "MERGED", PB: &PBState{Base: base}}, false},
		{"ended by no longer matching, enrolled, no PB state", form(string(base), yes()), &Entity{State: "OPEN", EndedAt: pbT0}, false},
	} {
		if c.e.Repo == "" {
			c.e.Repo = "example/repo"
		}
		if got := pbPending(c.fv, c.e, map[string]json.RawMessage{"example/repo": pbSchema(t)}); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// A read into the form moves the base only once the form shows it: one that did not land is read again.
func TestPBAPullMovesTheBaseOnlyOnceLanded(t *testing.T) {
	r := newPBRig(t, ghOld)
	jsonEq(t, r.round(nil, yes()), oldValues)
	jsonEq(t, r.round(nil, yes()), oldValues) // the form still has no slots: not landed, read again
	if r.e.PB.Base != nil || len(r.gh.mutations) != 0 {
		t.Fatalf("base moved before it landed: %+v", r.e.PB)
	}
	if set := r.round(oldValues, yes()); set != nil || string(r.e.PB.Base) != string(mustJSON(oldValues)) || r.e.PB.Pull != nil {
		t.Fatalf("landed: set %s state %+v", set, r.e.PB)
	}
}

// The stamp the renderer wrote, removed on GitHub, unenrolls the PR: the form's flag is set false so it stays so.
func TestPBRemovingTheStampUnenrolls(t *testing.T) {
	r, v := settledRig(t)
	r.settleThen(v)
	if !r.e.PB.Ours || len(r.gh.mutations) != 1 {
		t.Fatalf("not rendered: %+v %v", r.e.PB, r.gh.mutations)
	}
	r.gh.body = strings.Split(r.gh.body, "\n<!-- prbody:")[0] + "\n"
	r.round(v, yes())
	if r.e.PB != nil || string(r.flag) != `{"enrolled":false}` {
		t.Fatalf("state %+v flag %s", r.e.PB, r.flag)
	}
	r.round(v, no())
	if r.e.PB != nil || r.flag != nil || len(r.gh.mutations) != 1 {
		t.Fatalf("after: state %+v flag %s mutations %v", r.e.PB, r.flag, r.gh.mutations)
	}
}

// The branch moved between the record and the create: the body opened is rendered over the files it changes now.
func TestPRNewTheBodyIsRenderedAgainAtCreate(t *testing.T) {
	r := newPRRig(t)
	r.gh.compare = []string{"docs/a.md"}
	r.round(map[string]any{"p1": prAskBody()})
	if !strings.Contains(r.st.PRNews["p1"].Body, "- [x] N/A: no code") {
		t.Fatalf("recorded:\n%s", r.st.PRNews["p1"].Body)
	}
	r.gh.compare = []string{"src/a.go"}
	r.round(map[string]any{"p1": prAskBody()})
	if len(r.gh.mutations) != 1 || !strings.Contains(r.gh.body, "- [ ] N/A: no code") {
		t.Fatalf("opened with:\n%s", r.gh.body)
	}
}
