package ghcache

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
	"github.com/jack-work/ebac/sdk/prbody"
)

// Template drift and the one-shot body import (#92 P4). Synthesized fixtures only (prbody_test.go's template).

func driftSyncer(t *testing.T, gh *pbGH, now time.Time) *syncer {
	r := &pbRig{t: t, gh: gh, now: now, fields: []string{model.FieldPRBody, model.FieldPRCreate}, schema: pbSchema(t)}
	return r.syncer()
}

func schemaSHA(t *testing.T) string {
	sc, err := prbody.Load(pbSchema(t))
	if err != nil {
		t.Fatal(err)
	}
	return sc.TemplateSHA
}

// The blob is read once a day; a failed read keeps the last one; a write-only round reads nothing.
func TestDriftReadsTheTemplateOnceADay(t *testing.T) {
	gh := &pbGH{t: t, blob: strings.Repeat("a", 40)}
	st := &State{}
	driftSyncer(t, gh, pbT0).driftCheck(st, false)
	if gh.blobReads != 1 || st.Drift["example/repo"] == nil || st.Drift["example/repo"].SHA != strings.Repeat("a", 40) {
		t.Fatalf("first: reads %d state %+v", gh.blobReads, st.Drift)
	}
	driftSyncer(t, gh, pbT0.Add(DriftEvery-time.Minute)).driftCheck(st, false)
	driftSyncer(t, gh, pbT0.Add(2*DriftEvery)).driftCheck(st, true) // write-only round
	if gh.blobReads != 1 {
		t.Fatalf("read again within the day or on a write-only round: %d", gh.blobReads)
	}
	gh.blob, gh.blobErr = "", fmt.Errorf("HTTP 502")
	driftSyncer(t, gh, pbT0.Add(DriftEvery)).driftCheck(st, false)
	if gh.blobReads != 2 || st.Drift["example/repo"].SHA != strings.Repeat("a", 40) || !st.Drift["example/repo"].At.Equal(pbT0) {
		t.Fatalf("a failed read: reads %d state %+v", gh.blobReads, st.Drift["example/repo"])
	}
}

// A moved template refuses the render (an alarm on the PR, nothing written); at its schema's blob it renders.
func TestDriftAMovedTemplateRefusesTheRender(t *testing.T) {
	for _, c := range []struct {
		name   string
		main   string
		writes int
		alarm  bool
	}{
		{"moved", strings.Repeat("b", 40), 0, true},
		{"the schema's own", "", 1, false},
		{"not read yet", "-", 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, v := settledRig(t)
			main := c.main
			if main == "" {
				main = schemaSHA(t)
			}
			r.round(v, yes()) // settle
			r.now = r.now.Add(PBSettle)
			s := r.syncer()
			if main != "-" {
				s.drift = map[string]*Drift{"example/repo": {SHA: main}}
			}
			owned := map[string]json.RawMessage{"body": mustJSON(v), "prbody": mustJSON(map[string]bool{"enrolled": true})}
			s.prbody("k", r.e, &PR{ID: "PR_7", Number: 7, Body: r.gh.body, Author: &Login{Login: "ours"}}, GH{}, readForm(owned))
			_, up := r.e.Alarms["write-refused.prbody-template"]
			if len(r.gh.mutations) != c.writes || up != c.alarm {
				t.Fatalf("mutations %v alarms %v", r.gh.mutations, alarms(r.e))
			}
		})
	}
}

// The register carries one drift alarm per moved repo; none at the schema's blob.
func TestDriftTheRegisterNamesAMovedTemplate(t *testing.T) {
	s := driftSyncer(t, &pbGH{t: t}, pbT0)
	c := &creator{s: s, st: &State{}, p: s.p, reg: map[string]any{}}
	s.drift = map[string]*Drift{"example/repo": {SHA: schemaSHA(t)}}
	c.driftAlarms()
	if c.reg["alarm"] != nil {
		t.Fatalf("an alarm at the schema's blob: %v", c.reg)
	}
	s.drift["example/repo"].SHA = strings.Repeat("b", 40)
	c.driftAlarms()
	al, _ := c.reg["alarm"].(map[string]any)
	d, _ := al[AlarmTemplateDrift].(map[string]any)
	e, _ := d["example/repo"].(map[string]any)
	if e["main_sha"] != strings.Repeat("b", 40) || e["schema_sha"] != schemaSHA(t) {
		t.Fatalf("reg %v", c.reg)
	}
}

// A create is refused while the template has moved.
func TestDriftAMovedTemplateRefusesACreate(t *testing.T) {
	r := newPRRig(t)
	rr := &pbRig{t: t, gh: r.gh, now: pbT0, fields: r.fields, schema: pbSchema(t)}
	s := rr.syncer()
	s.drift = map[string]*Drift{"example/repo": {SHA: strings.Repeat("b", 40)}}
	c := &creator{s: s, st: r.st, p: s.p, reg: map[string]any{}}
	c.prs(map[string]json.RawMessage{"p1": mustJSON(prAskBody())})
	if cr := r.st.PRNews["p1"]; cr == nil || cr.State != "refused" || !strings.HasPrefix(cr.Detail, "template: the template moved to ") {
		t.Fatalf("state %+v", cr)
	}
}

// --- the import ---

type importRig struct {
	t     *testing.T
	gh    *pbGH
	st    *State
	ents  map[string]*Entity
	forms map[string]*formView
}

func newImportRig(t *testing.T) *importRig {
	return &importRig{t: t, gh: &pbGH{t: t, author: "ours", paths: []string{"src/a.go"}, bodies: map[string]string{}}, st: &State{},
		ents: map[string]*Entity{}, forms: map[string]*formView{}}
}

// add tracks PR n with the given form (author on the form's gh; body slots and flag optional).
func (r *importRig) add(n int, author, state string, body prbody.Values, enrolled *bool, ghBody string) string {
	k := ChildKey("example/repo", n)
	r.ents[k] = &Entity{Repo: "example/repo", N: n, State: state}
	owned := map[string]json.RawMessage{"gh": mustJSON(GH{Number: n, Author: author})}
	if body != nil {
		owned["body"] = mustJSON(body)
	}
	if enrolled != nil {
		owned["prbody"] = mustJSON(map[string]bool{"enrolled": *enrolled})
	}
	r.forms[k] = readForm(owned)
	r.gh.bodies[fmt.Sprint(n)] = ghBody
	return k
}

func (r *importRig) round(asks map[string]any) ([]plugin.FormWrite, map[string]any) {
	r.t.Helper()
	s := driftSyncer(r.t, r.gh, pbT0)
	c := &creator{s: s, st: r.st, p: s.p, reg: map[string]any{}}
	raw := map[string]json.RawMessage{}
	for id, a := range asks {
		raw[id] = mustJSON(a)
	}
	return c.imports(raw, r.ents, r.forms), c.reg
}

func writesBy(fws []plugin.FormWrite) map[string]plugin.FormWrite {
	out := map[string]plugin.FormWrite{}
	for _, f := range fws {
		out[f.Key] = f
	}
	return out
}

// Our open, unenrolled PR with no slots gets its body read into the form and what is missing listed; nothing
// else is touched; GitHub is never written; it runs once.
func TestImportReadsOurPRsBodiesIntoTheirForms(t *testing.T) {
	r := newImportRig(t)
	full := r.add(1, "ours", "OPEN", nil, nil, ghOld)
	gap := r.add(2, "ours", "OPEN", nil, nil, "## Summary\n\n- only this\n")
	r.add(3, "someone", "OPEN", nil, nil, ghOld)                            // another author's
	r.add(4, "ours", "MERGED", nil, nil, ghOld)                             // not open
	r.add(5, "ours", "OPEN", prbody.Values{"risk": "none - x"}, nil, ghOld) // slots already on the form
	r.add(6, "ours", "OPEN", nil, yes(), ghOld)                             // enrolled by its flag
	r.ents[r.add(7, "ours", "OPEN", nil, nil, ghOld)].PB = &PBState{}       // enrolled (renderer state)
	fws, reg := r.round(map[string]any{"i1": map[string]any{"repo": "example/repo"}})
	by := writesBy(fws)
	if len(by) != 2 || len(r.gh.mutations) != 0 {
		t.Fatalf("writes %v mutations %v", fws, r.gh.mutations)
	}
	if f := by[full]; string(f.Set["body"]) != string(mustJSON(oldValues)) || !reflect.DeepEqual(f.ExpectAbsent, []string{"body"}) ||
		!strings.Contains(string(f.Set["prbody_import"]), `"missing":null`) {
		t.Fatalf("PR 1: %+v %s", f, f.Set["prbody_import"])
	}
	var gi struct {
		Missing []string `json:"missing"`
	}
	_ = json.Unmarshal(by[gap].Set["prbody_import"], &gi)
	if !reflect.DeepEqual(gi.Missing, []string{"risk: required"}) {
		t.Fatalf("PR 2 missing %v", gi.Missing)
	}
	g, _ := reg["prbody_import"].(map[string]any)
	e, _ := g["i1"].(map[string]any)
	if e["done"] != true || e["prs"] != 2 || e["complete"] != 1 || !reflect.DeepEqual(e["missing"], map[string]int{"#2": 1}) {
		t.Fatalf("register %v", e)
	}
	fws, _ = r.round(map[string]any{"i1": map[string]any{"repo": "example/repo"}})
	if len(fws) != 0 {
		t.Fatalf("ran twice: %v", fws)
	}
	fws, _ = r.round(map[string]any{"i1": map[string]any{"repo": "example/repo"}, "i2": map[string]any{"repo": "example/repo"}})
	if len(fws) != 0 {
		t.Fatalf("a second request read the imported PRs again: %v", fws)
	}
}

// More than MaxImportPerRound: the rest next round; done only when none is left.
func TestImportIsBoundedPerRound(t *testing.T) {
	r := newImportRig(t)
	for n := 1; n <= MaxImportPerRound+1; n++ {
		r.add(n, "ours", "OPEN", nil, nil, ghOld)
	}
	ask := map[string]any{"i1": map[string]any{"repo": "example/repo"}}
	fws, _ := r.round(ask)
	if len(fws) != MaxImportPerRound || r.st.Imports["i1"].Done {
		t.Fatalf("first round: %d writes done %v", len(fws), r.st.Imports["i1"].Done)
	}
	fws, _ = r.round(ask)
	if len(fws) != 1 || !r.st.Imports["i1"].Done || r.st.Imports["i1"].PRs != MaxImportPerRound+1 {
		t.Fatalf("second round: %d writes state %+v", len(fws), r.st.Imports["i1"])
	}
}

// A withdrawn request is forgotten; an unparseable one is an alarm.
func TestImportRequestsComeAndGo(t *testing.T) {
	r := newImportRig(t)
	r.add(1, "ours", "OPEN", nil, nil, ghOld)
	r.round(map[string]any{"i1": map[string]any{"repo": "example/repo"}})
	r.round(nil)
	if r.st.Imports["i1"] != nil {
		t.Fatal("a withdrawn request kept")
	}
	_, reg := r.round(map[string]any{"i2": map[string]any{}})
	al, _ := reg["alarm"].(map[string]any)
	if u, _ := al[AlarmUnparseable].(map[string]any); u["prbody_import-i2"] == nil {
		t.Fatalf("reg %v", reg)
	}
}
