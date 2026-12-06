package main

import (
	"context"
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
