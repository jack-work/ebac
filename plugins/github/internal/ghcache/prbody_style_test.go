package ghcache

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gluck/ebac/sdk/prbody"
)

// #92g: the readable render reaches an enrolled PR the schema's style names once, with no seat edit (StyleEpoch);
// a PR the style does not name is never rewritten for it.

func styledSchema(t *testing.T, prs ...int) json.RawMessage {
	t.Helper()
	var s map[string]any
	if err := json.Unmarshal(pbSchema(t), &s); err != nil {
		t.Fatal(err)
	}
	s["style"] = map[string]any{"prs": prs, "figaro_version": "0.100.0"}
	raw := mustJSON(s)
	if _, err := prbody.Load(raw); err != nil {
		t.Fatalf("the styled test schema does not load: %v", err)
	}
	return raw
}

func TestPBAStyledPRIsRenderedOnceInTheReadableLayout(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.enrol()
	if len(r.gh.mutations) != 0 {
		t.Fatalf("written while enrolling: %v", r.gh.mutations)
	}
	r.schema = styledSchema(t, 7)
	r.round(oldValues, yes()) // no seat edit: the form is at its base
	if len(r.gh.mutations) != 1 {
		t.Fatalf("the styled PR must be rendered once with no edit: %v", r.gh.mutations)
	}
	for _, want := range []string{"**Risk:** none - old\n", "- old change\n", "\n---\n<sub>Agent-authored on behalf of John Kelliher by [figaro](https://github.com/jack-work/figaro) 0.100.0.</sub>\n"} {
		if !strings.Contains(r.gh.body, want) {
			t.Fatalf("the written body lacks %q:\n%s", want, r.gh.body)
		}
	}
	if r.e.PB.Style != StyleEpoch {
		t.Fatalf("the epoch is not recorded: %+v", r.e.PB)
	}
	r.now = pbT0.Add(PBSettle)
	r.round(oldValues, yes())
	if len(r.gh.mutations) != 1 {
		t.Fatalf("rendered again at the same epoch: %v", r.gh.mutations)
	}
}

func TestPBAPRTheStyleDoesNotNameIsNotRewritten(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.enrol()
	r.schema = styledSchema(t, 8)
	r.round(oldValues, yes())
	if len(r.gh.mutations) != 0 || r.e.PB.Style != 0 {
		t.Fatalf("a PR outside the style was written: %v %+v", r.gh.mutations, r.e.PB)
	}
}

// #92g review 1: a fresh PBState pulls a styled body edited on GitHub out of its layout (read loosely): the restyle
// does not fire on it (a loose read may have lost parts, and a restyle writes with no seat edit).
func TestPBALooselyReadStyledBodyIsNotRestyled(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.schema = styledSchema(t, 7)
	sc, err := prbody.Load(r.schema)
	if err != nil {
		t.Fatal(err)
	}
	body, refs := prbody.Render(sc, prbody.Input{Values: oldValues, ChangedPaths: []string{"src/a.go"}, PR: 7})
	if refs != nil {
		t.Fatal(refs)
	}
	r.gh.body = strings.Replace(body, "## Proof\n", "## Proof\n\nAn added line.\n", 1) + "\n<!-- prbody:enroll -->\n"
	pulled := r.round(nil, nil) // enrolled by the line: GitHub's body read into the form
	var vals prbody.Values
	if err := json.Unmarshal(pulled, &vals); err != nil || vals == nil {
		t.Fatalf("pulled %s: %v", pulled, err)
	}
	r.round(vals, nil) // the pull lands: base = the form
	r.now = pbT0.Add(PBSettle)
	r.round(vals, nil)
	if len(r.gh.mutations) != 0 {
		t.Fatalf("a loosely read body was restyled with no seat edit: %v\n%s", r.gh.mutations, r.gh.body)
	}
}
