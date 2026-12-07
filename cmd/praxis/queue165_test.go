package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/praxis"
)

// #165 (August auto-requeue), the CLI's side: a child's create ask names the queue its parent names, so the sync
// posts the child's work entry there.

const q165 = "@0000000000000000000000000000e663"

// A split of a parent carrying praxis.queue: every child's ask carries that queue; a parent with none: no child
// ask names one. RED today: the asks never carry a queue.
func TestSplitChildrenInheritTheParentsQueue(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue any // the parent's praxis.queue (nil: none)
	}{
		{"parent names a queue", q165},
		{"parent names none", nil},
	} {
		f := newFake()
		f.ensure(reg)
		var reqs []map[string]any
		f.answer = func(id string, req map[string]any) map[string]any {
			reqs = append(reqs, req)
			return created(f)(id, req)
		}
		parent := map[string]any{"topic": "Effort", "k": 0, "n": 1, "summary": "P", "delivers": "PD", "status": "claimed"}
		if tc.queue != nil {
			parent["queue"] = tc.queue
		}
		seedIssue(f, 1476, parent)
		app, _ := testApp(f)
		args := append([]string{"issue", "split", "1476", "--live-change", "no"}, childFiles(t, leafSpec("first", "does one", nil), leafSpec("second", "does two", nil))...)
		if err := app.Dispatch(context.Background(), args); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(reqs) != 2 {
			t.Fatalf("%s: %d asks", tc.name, len(reqs))
		}
		for i, r := range reqs {
			if r["queue"] != tc.queue {
				t.Errorf("%s: child %d ask queue %v, want %v", tc.name, i+1, r["queue"], tc.queue)
			}
			if r["trigger"] != "split" { // #165b: the work entry names the verb that caused it
				t.Errorf("%s: child %d ask trigger %v, want split", tc.name, i+1, r["trigger"])
			}
		}
		// The parent's queue stays on its form (the split rewrites the parent's praxis keys).
		if got := f.forms["@ebac-gh-cache-repo-issue-1476"]["praxis.queue"]; got != tc.queue {
			t.Errorf("%s: parent queue after the split %v", tc.name, got)
		}
	}
}

// 'issue new' under a parent takes the parent's queue unless --queue names one; a malformed --queue is refused
// (bad_queue) before any ask is written. RED if new drops the inheritance, lets --queue lose to the parent, or
// writes an ask with a malformed queue.
func TestNewTakesItsParentsQueueOrItsOwn(t *testing.T) {
	const own = "@0000000000000000000000000000e664"
	for _, tc := range []struct {
		name string
		flag string
		want any
		rule praxis.Rule
	}{
		{"inherited", "", q165, ""},
		{"its own", own, own, ""},
		{"short id", "@00000000", nil, praxis.RuleBadQueue},
		{"uppercase hex", "@0000000000000000000000000000E663", nil, praxis.RuleBadQueue},
		{"no @", "0000000000000000000000000000e6630", nil, praxis.RuleBadQueue},
	} {
		f := newFake()
		f.ensure(reg)
		var reqs []map[string]any
		f.answer = func(id string, req map[string]any) map[string]any {
			reqs = append(reqs, req)
			return created(f)(id, req)
		}
		seedIssue(f, 1476, map[string]any{"topic": "Effort", "k": 0, "n": 2, "summary": "P", "delivers": "PD", "status": "split", "queue": q165,
			"children": []any{map[string]any{"number": 1477, "k": 1, "summary": "a", "status": "claimed"}}})
		app, _ := testApp(f)
		args := append([]string{"issue", "new", "--topic", "Effort", "--k", "2", "--n", "2", "--parent", "1476", "--summary", "s", "--delivers", "d", "--live-change", "no"}, leafFlags()...)
		if tc.flag != "" {
			args = append(args, "--queue", tc.flag)
		}
		err := app.Dispatch(context.Background(), args)
		var ref *praxis.Refusal
		if tc.rule != "" {
			if !errors.As(err, &ref) || ref.Rule != tc.rule || len(f.sets) != 0 {
				t.Errorf("%s: err %v, sets %v; want %s and no ask", tc.name, err, f.sets, tc.rule)
			}
			continue
		}
		if err != nil || len(reqs) != 1 || reqs[0]["queue"] != tc.want {
			t.Errorf("%s: err %v asks %v", tc.name, err, reqs)
		}
		if err == nil && !strings.HasPrefix(f.sets[0], reg+" ours.praxis_new.") {
			t.Errorf("%s: first write %v", tc.name, f.sets)
		}
	}
}
