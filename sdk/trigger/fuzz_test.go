package trigger

import (
	"encoding/json"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func refGlob(g, p string) bool {
	if p == "" {
		return false
	}
	gs, ps := strings.Split(g, "/"), strings.Split(p, "/")
	memo := map[[2]int]bool{}
	var m func(i, j int) bool
	m = func(i, j int) bool {
		k := [2]int{i, j}
		if v, ok := memo[k]; ok {
			return v
		}
		var r bool
		switch {
		case i == len(gs):
			r = j == len(ps)
		case gs[i] == "**":
			r = m(i+1, j) || (j < len(ps) && m(i, j+1))
		case j == len(ps):
			r = false
		default:
			ok, _ := path.Match(gs[i], ps[j])
			r = ok && m(i+1, j+1)
		}
		memo[k] = r
		return r
	}
	return m(0, 0)
}

func seedGlobs(f *testing.F) {
	for _, s := range [][2]string{
		{"*/*/*/*.md", "2026/12/06/note.md"},
		{"**/*.md", "a/b/c.md"},
		{"**", "x"},
		{"2026/**", "2026"},
		{"a/**/b", "a/b"},
		{"a/**/b/**/c", "a/x/b/y/c"},
		{"[", "a"},
		{"a[b", "ab"},
		{"*/*", "//"},
		{"2026/*/*/design*.md", "2026/12/06/design-r2.md"},
		{"*", "\u00e9"},
		{"?", "\u00e9"},
		{"a\\/b", "a/b"},
		{"**/**/**", "a/b/c"},
	} {
		f.Add(s[0], s[1])
	}
}

func FuzzGlobAgainstReference(f *testing.F) {
	seedGlobs(f)
	f.Fuzz(func(t *testing.T, g, p string) {
		if len(g) > 200 || len(p) > 200 || strings.Count(g, "**") > 3 {
			t.Skip()
		}
		if got, want := Glob(g, p), refGlob(g, p); got != want {
			t.Fatalf("Glob(%q,%q)=%v, reference=%v", g, p, got, want)
		}
	})
}

func FuzzCheckGlobAcceptsOnlyApplicable(f *testing.F) {
	seedGlobs(f)
	f.Fuzz(func(t *testing.T, g, p string) {
		if len(g) > 200 || len(p) > 200 || strings.Count(g, "**") > 3 {
			t.Skip()
		}
		if CheckGlob(g) != nil {
			return
		}
		for _, seg := range strings.Split(g, "/") {
			if seg == "**" {
				continue
			}
			for _, ps := range strings.Split(p, "/") {
				if _, err := path.Match(seg, ps); err != nil {
					t.Fatalf("CheckGlob(%q) ok but path.Match(%q,%q) errors: %v", g, seg, ps, err)
				}
			}
		}
		if p != "" && Glob(g, p) && strings.TrimSpace(g) == "" {
			t.Fatalf("blank glob %q matched %q", g, p)
		}
	})
}

func FuzzParseRules(f *testing.F) {
	for _, s := range []string{
		`[{"default":true,"action":"wake"}]`,
		`[{"from":"operator","action":"record"},{"default":true,"action":"wake"}]`,
		`[{"path":"*/*/*/*.md","action":"drop"},{"default":true,"action":"keep"}]`,
		`[{"not_from":null,"action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"not_from":"","action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"contains":["a",""],"to":"@r","action":"keep"},{"default":true,"action":"record"}]`,
		`[{"role_in_path":true,"action":"wake"},{"default":true,"action":"keep"}]`,
		`[{"stamp_role":"*","regex":"(?i)x+","kind":["comment_new"],"action":"wake"},{"default":true,"action":"drop"}]`,
		`"[{\"default\":true,\"action\":\"wake\"}]"`,
		`null`, `[]`, `{}`, `[{"action":"wake"}]`,
	} {
		f.Add([]byte(s), "alice", "2026/12/06/note.md", "hello World", "teams_new")
	}
	f.Fuzz(func(t *testing.T, raw []byte, author, p, text, kind string) {
		rs, err := Parse(json.RawMessage(raw))
		if err != nil {
			return
		}
		if len(rs) == 0 || !rs[len(rs)-1].Default {
			t.Fatalf("Parse accepted %q without a final default", raw)
		}
		for i, r := range rs {
			if r.Default && i != len(rs)-1 {
				t.Fatalf("default rule not last in accepted %q", raw)
			}
		}
		again, err := Parse(rs.JSON())
		if err != nil {
			t.Fatalf("Parse(%q) ok but its own JSON does not parse: %v\n%s", raw, err, rs.JSON())
		}
		strip := func(rs Rules) Rules {
			out := make(Rules, len(rs))
			for i, r := range rs {
				r.re = nil
				out[i] = r
			}
			return out
		}
		if !reflect.DeepEqual(strip(rs), strip(again)) {
			t.Fatalf("round trip changed rules for %q:\n%#v\n%#v", raw, strip(rs), strip(again))
		}
		roles := map[string]string{"alpha": "@alpha", "note": "@note"}
		evs := []model.Event{
			{Kind: model.EventKind(kind), Author: author, AuthorID: "8:orgid:" + author, Path: p, Text: text, Tier: model.TierRecord},
			{Kind: model.EventKind(kind), Author: author, Path: p, Detail: text},
			{},
		}
		kept, dropped := rs.Apply(evs, roles)
		if len(kept)+len(dropped) != len(evs) {
			t.Fatalf("Apply lost events: %d in, %d kept, %d dropped (rules %q)", len(evs), len(kept), len(dropped), raw)
		}
		for _, e := range kept {
			if e.Route != "" && !strings.HasPrefix(e.Route, "@") {
				t.Fatalf("route %q is not a role form (rules %q)", e.Route, raw)
			}
		}
	})
}

func FuzzStampRole(f *testing.F) {
	f.Add("Figaro 0123456789abcdef (backend) ⟩ ada")
	f.Add("Figaro 0123456789abcdef (backend)")
	f.Add("  Figaro 0123456789abcdef (backend)  ⟩ x")
	f.Add("Figaro 0123456789abcdef (back\u2011end) ⟩ x")
	f.Add("Figaro 0123456789abcdef (backend)\n ⟩ x")
	f.Add("\u00a0Figaro 0123456789abcdef (backend) ⟩ x")
	f.Add("Figaro 0123456789abcdef (backend) ⟩ Figaro 0123456789abcdef (other) ⟩ x")
	f.Fuzz(func(t *testing.T, author string) {
		role := StampRole(author)
		if role == "" {
			return
		}
		if len(role) > 40 || strings.Trim(role, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			t.Fatalf("StampRole(%q)=%q outside [a-z0-9-]{1,40}", author, role)
		}
		alias, _, _ := strings.Cut(author, " ⟩ ")
		if !strings.HasPrefix(strings.TrimSpace(alias), "Figaro ") {
			t.Fatalf("StampRole(%q)=%q but the alias is not a Figaro stamp", author, role)
		}
		if strings.TrimSpace(alias) != alias {
			t.Logf("padded alias accepted: %q", author)
		}
	})
}

func FuzzSenderMatch(f *testing.F) {
	f.Add("operator", "Ada Example", OperatorSender)
	f.Add("Alice", "alice", "")
	f.Add("\u00dc", "\u00fc", "")
	f.Add("\u212a", "k", "")
	f.Add("", "", "")
	f.Add("8:ORGID:ABC", "x", "8:orgid:abc")
	f.Fuzz(func(t *testing.T, name, author, id string) {
		e := model.Event{Author: author, AuthorID: id}
		got := senderIs(name, e)
		if strings.TrimSpace(name) == "" && got {
			t.Fatalf("blank name %q matched sender %q/%q", name, author, id)
		}
		if got && author == "" && id == "" && !strings.EqualFold(strings.TrimSpace(name), "operator") {
			t.Fatalf("name %q matched an event with no sender", name)
		}
	})
}
