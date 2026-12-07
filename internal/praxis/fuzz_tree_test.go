package praxis

import (
	"encoding/json"
	"strings"
	"testing"
)

func seedForms() [][]byte {
	return [][]byte{
		[]byte(`{"praxis":{"topic":"t","k":0,"n":3,"summary":"s","delivers":"d","status":"claimed","id":"0123456789ab"}}`),
		[]byte(`{"praxis":{"topic":"t","k":2,"n":3,"parent":7,"summary":"s","delivers":"d","status":"in-progress","files":"a.go","children":[4,"#5",{"k":1,"summary":"c","status":"done"}]}}`),
		[]byte(`{"praxis.topic":"t","praxis.k":"#1","praxis.n":"3","praxis.parent":"9","praxis.summary":"s","praxis.delivers":"d","praxis.status":"split","praxis.children":["#3"]}`),
		[]byte(`{"praxis":{"topic":"t","k":0,"n":1,"summary":"s\n<!-- praxis-id: ffffffffffff -->","delivers":"d","status":"claimed"}}`),
		[]byte(`{"praxis":{"topic":"t","k":0,"n":1,"summary":"s","delivers":"d","status":"resolved","reason":"superseded:#3"}}`),
		[]byte(`{"praxis":{"topic":"t","k":0,"n":1,"summary":"s","delivers":"d","status":"claimed","live_change":"yes","repro":"r","verify":["v"],"risks":["x"],"assumptions":[{"text":"a","proof":"test"}],"critical_paths":[{"path":"p"}]}}`),
		[]byte(`{"praxis":{"children":[1.5,null,[],{"k":-1}]}}`),
	}
}

func FuzzFromFormValidateRender(f *testing.F) {
	for _, s := range seedForms() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var form map[string]any
		if json.Unmarshal(raw, &form) != nil {
			return
		}
		is, err := FromForm(form)
		if err != nil {
			return
		}
		verr := Validate(is, nil)
		r, rerr := Render(is, nil)
		if (verr == nil) != (rerr == nil) {
			t.Fatalf("Validate=%v Render=%v", verr, rerr)
		}
		if _, ok := verr.(*Refusal); verr != nil && !ok {
			t.Fatalf("Validate returned %T, not *Refusal", verr)
		}
		_ = PositionN(is, nil)
		_ = AncestorPath([]Issue{is, is})
		_ = Title(is)
		_ = Body(is)
		_, _ = RenderNew(is, nil)
		_ = r
	})
}

func FuzzValidateEdgeMatchesTable(f *testing.F) {
	for _, s := range Statuses {
		f.Add(string(s), string(Done))
	}
	f.Add("", "claimed")
	f.Add("claimed", "")
	f.Add("Claimed", "claimed")
	f.Fuzz(func(t *testing.T, from, to string) {
		err := ValidateEdge(Status(from), Status(to))
		legal := Status(from).validOrForeign() && Status(to).valid()
		if err == nil && !legal {
			t.Fatalf("ValidateEdge(%q,%q) ok with an unknown status", from, to)
		}
		if err == nil && from != to {
			found := false
			for _, n := range Next(Status(from)) {
				found = found || string(n) == to
			}
			if !found {
				t.Fatalf("edge %q -> %q allowed but not in Next", from, to)
			}
		}
		if err != nil {
			if _, ok := err.(*Refusal); !ok {
				t.Fatalf("%T", err)
			}
		}
		if Status(from).Terminal() && from != to && err == nil {
			t.Fatalf("terminal %q left to %q", from, to)
		}
	})
}

func (s Status) validOrForeign() bool { return s == Foreign || s.valid() }

func FuzzTreeShape(f *testing.F) {
	f.Add(uint8(3), uint8(1), uint8(3), uint8(2), uint8(9), uint8(5))
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0), uint8(0), uint8(0))
	f.Add(uint8(7), uint8(8), uint8(2), uint8(1), uint8(7), uint8(7))
	f.Fuzz(func(t *testing.T, n, k, pn, pk, num, parent uint8) {
		base := Issue{Topic: "t", Summary: "s", Delivers: "d", Status: Claimed, N: int(n % 12), K: int(k % 14), Number: int(num), Parent: int(parent)}
		ps := &ParentState{Number: int(parent), Open: true, Status: Claimed, N: int(pn % 12)}
		err := Validate(base, ps)
		if err == nil {
			if base.N < 1 || base.K < 0 || base.K > base.N {
				t.Fatalf("accepted k=%d n=%d", base.K, base.N)
			}
			if base.K >= 1 && base.Parent == 0 {
				t.Fatalf("a child with no parent was accepted")
			}
			if base.Parent != 0 && base.Parent == base.Number {
				t.Fatalf("self parent accepted")
			}
			if ps.N > 0 && base.Parent != 0 && base.K > ps.N {
				t.Fatalf("k %d over parent n %d accepted", base.K, ps.N)
			}
			if r, _ := Render(base, ps); !strings.HasPrefix(r.Title, "[t]") {
				t.Fatalf("title %q", r.Title)
			}
		}
		for _, d := range []int{1, 2, 3} {
			chain := make([]Issue, d)
			for i := range chain {
				chain[i] = Issue{K: int(pk%5) + i, N: int(pn % 9)}
			}
			if got := AncestorPath(chain); len(got) > len(chain) {
				t.Fatalf("path longer than chain")
			}
		}
	})
}
