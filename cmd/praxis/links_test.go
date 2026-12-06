package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// issue-trees: the links the order page walks (parent_form, children[].form) survive every praxis write.
func TestAStatusWriteKeepsTheFormLinks(t *testing.T) {
	f := newFake()
	f.ensure(reg)
	seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 2, "summary": "P", "delivers": "PD", "status": "split",
		"parent_form": "@0000000000000000000000000000000a",
		"children": []map[string]any{
			{"number": 1477, "k": 1, "summary": "a", "status": "claimed", "id": "aaaaaaaaaaa1", "form": "@00000000000000000000000000000477"},
			{"k": 2, "summary": "b", "status": "claimed", "id": "aaaaaaaaaaa2", "state": "pending"},
		}})
	app, _ := testApp(f)
	if err := app.Dispatch(context.Background(), strings.Fields("issue done 1476 --pr 9")); err != nil {
		t.Fatal(err)
	}
	p := f.forms["@ebac-gh-cache-repo-issue-1476"]
	if p["praxis.parent_form"] != "@0000000000000000000000000000000a" {
		t.Fatalf("parent_form = %v", p["praxis.parent_form"])
	}
	want := `[{"form":"@00000000000000000000000000000477","id":"aaaaaaaaaaa1","k":1,"number":1477,"status":"claimed","summary":"a"},` +
		`{"id":"aaaaaaaaaaa2","k":2,"state":"pending","status":"claimed","summary":"b"}]`
	if got := jsonOf(p["praxis.children"]); got != want {
		t.Fatalf("children\n got %s\nwant %s", got, want)
	}
}

func splitTwo(t *testing.T, f *fakeForms) *App {
	t.Helper()
	f.ensure(reg)
	seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "P", "delivers": "PD", "status": "claimed"})
	app, _ := testApp(f)
	args := append([]string{"issue", "split", "1476", "--live-change", "no"}, childFiles(t, leafSpec("first", "does one", nil), leafSpec("second", "does two", nil))...)
	if err := app.Dispatch(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestSplitWritesTheChildrenPendingThenEachFormAsItIsMinted(t *testing.T) {
	f := newFake()
	var seen []string
	f.answer = func(id string, req map[string]any) map[string]any {
		seen = append(seen, jsonOf(f.forms["@ebac-gh-cache-repo-issue-1476"]["praxis.children"]))
		return created(f)(id, req)
	}
	splitTwo(t, f)
	want := []string{
		`[{"id":"aaaaaaaaaaa1","k":1,"state":"pending","status":"claimed","summary":"first"},{"id":"aaaaaaaaaaa2","k":2,"state":"pending","status":"claimed","summary":"second"}]`,
		`[{"form":"@ebac-gh-cache-repo-issue-5001","id":"aaaaaaaaaaa1","k":1,"number":5001,"status":"claimed","summary":"first"},{"id":"aaaaaaaaaaa2","k":2,"state":"pending","status":"claimed","summary":"second"}]`,
	}
	if len(seen) != 2 || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("the parent's children as each child was asked for\n got %q\nwant %q", seen, want)
	}
}

// formLater is the sync answering created before the issue's form is held: the form comes after polls more.
type formLater struct {
	*fakeForms
	polls int
	after int
}

func (l *formLater) Get(ctx context.Context, ref string) (map[string]any, error) {
	if ref == reg {
		for k, v := range l.forms[reg] {
			if strings.HasPrefix(k, "sync.praxis_new.") {
				r := v.(map[string]any)
				if r["form"] == "" {
					if l.polls++; l.after > 0 && l.polls >= l.after {
						r["form"] = fmt.Sprintf("@ebac-gh-cache-repo-issue-%v", r["issue"])
						l.polls = 0
					}
				}
			}
		}
	}
	return l.fakeForms.Get(ctx, ref)
}

func noFormYet(f *fakeForms) func(string, map[string]any) map[string]any {
	return func(id string, req map[string]any) map[string]any {
		a := created(f)(id, req)
		a["sync.praxis_new."+id].(map[string]any)["form"] = ""
		return a
	}
}

func TestAChildGainsItsFormOnlyOnceTheSyncNamesIt(t *testing.T) {
	f := newFake()
	f.answer = noFormYet(f)
	l := &formLater{fakeForms: f, after: 3}
	f.ensure(reg)
	seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "P", "delivers": "PD", "status": "claimed"})
	app, out := testApp(f)
	app.Forms = l
	args := append([]string{"issue", "split", "1476", "--live-change", "no"}, childFiles(t, leafSpec("first", "does one", nil), leafSpec("second", "does two", nil))...)
	if err := app.Dispatch(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	got := jsonOf(f.forms["@ebac-gh-cache-repo-issue-1476"]["praxis.children"])
	want := `[{"form":"@ebac-gh-cache-repo-issue-5001","id":"aaaaaaaaaaa1","k":1,"number":5001,"status":"claimed","summary":"first"},` +
		`{"form":"@ebac-gh-cache-repo-issue-5002","id":"aaaaaaaaaaa2","k":2,"number":5002,"status":"claimed","summary":"second"}]`
	if got != want {
		t.Fatalf("children\n got %s\nwant %s", got, want)
	}
	if out.String() != "#5001 @ebac-gh-cache-repo-issue-5001\n#5002 @ebac-gh-cache-repo-issue-5002\n" {
		t.Fatalf("out = %q", out.String())
	}
}

func TestAChildWhoseFormNeverComesStaysPendingWithItsNumber(t *testing.T) {
	f := newFake()
	f.answer = noFormYet(f)
	splitTwo(t, f)
	p := f.forms["@ebac-gh-cache-repo-issue-1476"]
	want := `[{"id":"aaaaaaaaaaa1","k":1,"number":5001,"state":"pending","status":"claimed","summary":"first"},` +
		`{"id":"aaaaaaaaaaa2","k":2,"number":5002,"state":"pending","status":"claimed","summary":"second"}]`
	if got := jsonOf(p["praxis.children"]); got != want {
		t.Fatalf("children\n got %s\nwant %s", got, want)
	}
	if p["praxis.status"] != "split" {
		t.Fatalf("status = %v", p["praxis.status"])
	}
}
