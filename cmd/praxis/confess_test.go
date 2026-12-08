package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// seedStack: issue 0 #700 with pieces #701 (in-progress, planned files + verify), #702 and #703 (claimed),
// and merged PR #900's cached form (a deferred line and one open thread).
func seedStack(f *fakeForms) {
	seedIssue(f, 700, map[string]any{"topic": "Async stamp", "k": 0, "n": 3, "summary": "root", "delivers": "d", "status": "split",
		"children": []any{map[string]any{"number": 701, "k": 1, "summary": "slot", "status": "in-progress"},
			map[string]any{"number": 702, "k": 2, "summary": "stamp", "status": "claimed"},
			map[string]any{"number": 703, "k": 3, "summary": "cli", "status": "claimed"}}})
	seedIssue(f, 701, map[string]any{"topic": "Async stamp", "k": 1, "n": 3, "parent": 700, "summary": "slot", "delivers": "d", "status": "in-progress",
		"files": []any{"crates/slot/src/lib.rs: the store"}, "verify": []any{"cargo test -p slot slot_test"}})
	seedIssue(f, 702, map[string]any{"topic": "Async stamp", "k": 2, "n": 3, "parent": 700, "summary": "stamp", "delivers": "d", "status": "claimed"})
	seedIssue(f, 703, map[string]any{"topic": "Async stamp", "k": 3, "n": 3, "parent": 700, "summary": "cli", "delivers": "d", "status": "claimed"})
	pr := f.ensure("@ebac-gh-cache-repo-pr-900")
	pr["gh.body.text"] = "Summary\n\n## Follow-up\n- move the cache to Redis\n"
	pr["gh.threads"] = map[string]any{"T1": map[string]any{"path": "crates/slot/src/lib.rs", "resolved": false},
		"T2": map[string]any{"path": "x.rs", "resolved": true}}
}

func write(t *testing.T, name, body string) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfessMergeRecordsOnIssue0(t *testing.T) {
	f := newFake()
	seedStack(f)
	a, out := testApp(f)
	changed := write(t, "changed", "crates/slot/src/lib.rs\ncrates/orch/src/main.rs\n")
	ops := write(t, "ops.json", `[{"op":"reparent","issue":703,"parent":701},{"op":"retire","issue":702,"reason":"obsolete"}]`)
	if err := a.Dispatch(context.Background(), []string{"issue", "confess", "701", "--pr", "900", "--changed-from", changed, "--ops", ops}); err != nil {
		t.Fatal(err)
	}
	cs, err := confessions(nested(f.forms["@ebac-gh-cache-repo-issue-700"]))
	if err != nil || len(cs) != 1 {
		t.Fatalf("confessions on #700: %v %v", cs, err)
	}
	c := cs[0]
	if c.Trigger != "merge #900" || c.Verdict != "deviated" || c.Issue != 701 || c.AppliedAt != "" {
		t.Fatalf("record %+v", c)
	}
	kinds := map[string]int{}
	for _, d := range c.Deviations {
		kinds[d.Kind]++
	}
	if kinds["unplanned-file"] != 1 || kinds["untested-check"] != 1 || kinds["deferred"] != 1 || kinds["open-thread"] != 1 {
		t.Fatalf("deviations %+v", c.Deviations)
	}
	if !strings.Contains(out.String(), "praxis issue repraxis 700 --confession "+c.ID) {
		t.Fatalf("output: %s", out.String())
	}
	for _, s := range f.sets { // confess writes only the record; nothing restructures before repraxis
		if !strings.HasSuffix(s, "praxis.confessions") {
			t.Fatalf("confess wrote %s", s)
		}
	}
}

func TestConfessRefusals(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"C6 deviated without ops", []string{"--pr", "900", "--changed-from", "CHANGED"}, "confess_no_ops"},
		{"C5 a second issue 0", []string{"--trigger", "re-cut", "--ops", "PARALLEL"}, "confess_parallel_tree"},
		{"neither trigger", nil, "exactly one of"},
		{"pr without changed files", []string{"--pr", "900"}, "--changed-from"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			seedStack(f)
			a, _ := testApp(f)
			changed := write(t, "c", "crates/orch/src/main.rs\n")
			par := write(t, "p.json", `[{"op":"add","parent":700,"k":0,"keys":{"summary":"second root"}}]`)
			args := []string{"issue", "confess", "701"}
			for _, x := range c.args {
				x = strings.ReplaceAll(strings.ReplaceAll(x, "CHANGED", changed), "PARALLEL", par)
				args = append(args, x)
			}
			err := a.Dispatch(ctx, args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			if _, ok := f.forms["@ebac-gh-cache-repo-issue-700"]["praxis.confessions"]; ok {
				t.Fatal("a refused confession was recorded")
			}
		})
	}
}

// R1 + R2: repraxis applies the restructure onto the existing hierarchy, stamps, comments once; a re-run is a no-op.
func TestRepraxisAppliesOnce(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	seedStack(f)
	a, _ := testApp(f)
	ops := write(t, "ops.json", `[{"op":"reparent","issue":703,"parent":701},{"op":"retire","issue":702,"reason":"obsolete"},`+
		`{"op":"update","issue":701,"keys":{"delivers":"the slot, as built"}}]`)
	if err := a.Dispatch(ctx, []string{"issue", "confess", "700", "--trigger", "re-praxis issue 0 with the full design", "--ops", ops}); err != nil {
		t.Fatal(err)
	}
	cs, _ := confessions(nested(f.forms["@ebac-gh-cache-repo-issue-700"]))
	id := cs[0].ID
	if err := a.Dispatch(ctx, []string{"issue", "repraxis", "700", "--confession", id}); err != nil {
		t.Fatal(err)
	}
	m := func(n string) map[string]any { return f.forms["@ebac-gh-cache-repo-issue-"+n] }
	if fmtv(m("703")["praxis.parent"]) != "701" {
		t.Fatalf("#703 parent %v", m("703")["praxis.parent"])
	}
	if fmtv(m("702")["praxis.status"]) != "resolved" || fmtv(m("702")["praxis.reason"]) != "obsolete" {
		t.Fatalf("#702 %v %v", m("702")["praxis.status"], m("702")["praxis.reason"])
	}
	if fmtv(m("701")["praxis.delivers"]) != "the slot, as built" {
		t.Fatalf("#701 delivers %v", m("701")["praxis.delivers"])
	}
	if !strings.Contains(fmtv(m("701")["praxis.children"]), "703") || strings.Contains(fmtv(m("700")["praxis.children"]), "703") {
		t.Fatalf("children: #700 %v, #701 %v", m("700")["praxis.children"], m("701")["praxis.children"])
	}
	for _, n := range []string{"700", "701", "702", "703"} {
		if fmtv(m(n)["praxis.confessed_by"]) != id {
			t.Fatalf("#%s confessed_by %v", n, m(n)["praxis.confessed_by"])
		}
	}
	body := fmtv(m("700")["want.comments.new.confess-"+id])
	if !strings.Contains(body, "#703 moved under #701") || !strings.Contains(body, "#702 retired (obsolete)") {
		t.Fatalf("comment %s", body)
	}
	cs, _ = confessions(nested(m("700")))
	if cs[0].AppliedAt == "" {
		t.Fatal("applied_at not set")
	}
	n := len(f.sets)
	if err := a.Dispatch(ctx, []string{"issue", "repraxis", "700", "--confession", id}); err != nil {
		t.Fatal(err)
	}
	if len(f.sets) != n {
		t.Fatalf("R2: a re-run wrote %v", f.sets[n:])
	}
}

func fmtv(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// failOnce makes the first Set of one (ref, key) fail, like a figaro write lost mid-run.
type failOnce struct {
	*fakeForms
	ref, key string
	done     bool
}

func (f *failOnce) Set(ctx context.Context, ref, key string, value any) error {
	if !f.done && ref == f.ref && key == f.key {
		f.done = true
		return errors.New("figaro form set: connection reset")
	}
	return f.fakeForms.Set(ctx, ref, key, value)
}

// adopting answers a request by id: the same id gets the same issue (the sync adopts by the praxis-id marker).
func adopting(f *fakeForms) func(string, map[string]any) map[string]any {
	byID := map[string]int{}
	return func(id string, req map[string]any) map[string]any {
		n, ok := byID[id]
		if !ok {
			f.next++
			n = 5000 + f.next
			byID[id] = n
			form := f.ensure(fmt.Sprintf("@ebac-gh-cache-repo-issue-%d", n))
			form["gh.state"] = "open"
			for k, v := range req { // the sync mints the form holding the praxis keys (and the request id)
				switch k {
				case "repo", "by", "trigger", "at":
				default:
					form["praxis."+k] = norm(v)
				}
			}
		}
		return map[string]any{"sync.praxis_new." + id: map[string]any{"state": "created", "issue": n, "form": fmt.Sprintf("@ebac-gh-cache-repo-issue-%d", n)}}
	}
}

// minting answers every request with a new issue (no memory: the sync's created record expired), writing the praxis
// keys and the request id on the minted form as the real sync does.
func minting(f *fakeForms) func(string, map[string]any) map[string]any {
	return func(id string, req map[string]any) map[string]any {
		f.next++
		n := 5000 + f.next
		form := f.ensure(fmt.Sprintf("@ebac-gh-cache-repo-issue-%d", n))
		form["gh.state"] = "open"
		for k, v := range req {
			switch k {
			case "repo", "by", "trigger", "at":
			default:
				form["praxis."+k] = norm(v)
			}
		}
		return map[string]any{"sync.praxis_new." + id: map[string]any{"state": "created", "issue": n, "form": fmt.Sprintf("@ebac-gh-cache-repo-issue-%d", n)}}
	}
}

// review r1 B1 + B2: a repraxis that fails partway converges on a re-run: no second issue, no orphan.
func TestRepraxisConvergesAfterAFailure(t *testing.T) {
	ctx := context.Background()
	leaf := `"why":"w","approach":"a","files":["f.go: x"],"needs":["none"],"verify":["go test ./x"],"mutation":"none: docs",` +
		`"must_not_break":["b"],"size":"1 file","risks":["r"],"live_change":"no","delivers":"d"`
	cases := []struct {
		name, ops, failRef, failKey string
		minted                      int
		expire                      bool // review r2 C1: the re-run comes after the sync's created record expired
	}{
		{"B1 add, then the next op fails once",
			`[{"op":"retire","issue":702,"reason":"obsolete"},{"op":"add","parent":700,"k":2,"keys":{"summary":"carry",` + leaf + `}},` +
				`{"op":"reparent","issue":703,"parent":701}]`, "@ebac-gh-cache-repo-issue-701", "praxis.children", 1, false},
		{"C1 add, a failure, the created record expires, then the re-run",
			`[{"op":"retire","issue":702,"reason":"obsolete"},{"op":"add","parent":700,"k":2,"keys":{"summary":"carry",` + leaf + `}},` +
				`{"op":"reparent","issue":703,"parent":701}]`, "@ebac-gh-cache-repo-issue-701", "praxis.children", 1, true},
		{"B2 reparent, the moved piece's own write fails once (after r1 dropped it from its old parent)",
			`[{"op":"reparent","issue":703,"parent":701}]`, "@ebac-gh-cache-repo-issue-703", "praxis.parent", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ff := newFake()
			ff.ensure(reg)
			ff.answer = adopting(ff)
			if c.expire {
				ff.answer = minting(ff)
			}
			seedStack(ff)
			f := &failOnce{fakeForms: ff, ref: c.failRef, key: c.failKey}
			a, _ := testApp(ff)
			a.Forms = f
			ops := write(t, "ops.json", c.ops)
			if err := a.Dispatch(ctx, []string{"issue", "confess", "700", "--trigger", "re-cut", "--ops", ops}); err != nil {
				t.Fatal(err)
			}
			cs, _ := confessions(nested(ff.forms["@ebac-gh-cache-repo-issue-700"]))
			id := cs[0].ID
			if err := a.Dispatch(ctx, []string{"issue", "repraxis", "700", "--confession", id}); err == nil {
				t.Fatal("the injected failure did not fail the run")
			}
			if c.expire { // the sync's created record is gone (24 h): only the minted form remembers the request
				for k := range ff.forms[reg] {
					if strings.HasPrefix(k, "sync.praxis_new.") {
						delete(ff.forms[reg], k)
					}
				}
			}
			if err := a.Dispatch(ctx, []string{"issue", "repraxis", "700", "--confession", id}); err != nil {
				t.Fatalf("re-run: %v", err)
			}
			if ff.next != c.minted {
				t.Fatalf("B1: %d issues minted, want %d", ff.next, c.minted)
			}
			m := func(n string) map[string]any { return ff.forms["@ebac-gh-cache-repo-issue-"+n] }
			if c.minted == 1 && strings.Count(fmtv(m("700")["praxis.children"]), `"number":5001`) != 1 {
				t.Fatalf("B1: #700 children %v", m("700")["praxis.children"])
			}
			if strings.Count(fmtv(m("701")["praxis.children"]), `"number":703`) != 1 {
				t.Fatalf("#701 children %v", m("701")["praxis.children"])
			}
			if strings.Contains(fmtv(m("700")["praxis.children"]), `"number":703`) || fmtv(m("703")["praxis.parent"]) != "701" {
				t.Fatalf("B2: #700 children %v, #703 parent %v", m("700")["praxis.children"], m("703")["praxis.parent"])
			}
		})
	}
}
