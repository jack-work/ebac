package keel

import (
	"context"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// A reply or a resolve reaches only a thread on one of the critic's paths, as the fresh thread read places it; a
// thread the read does not know is refused. Inputs: the thread a post names and where the read puts it.
func TestKeelReplyAndResolveStayOnTheCriticsPaths(t *testing.T) {
	byPath := map[string][]Thread{
		"2026/12/07/pivot/tree.md": {{ID: "in1"}},
		"2026/12/07/pivotal/x.md":  {{ID: "near"}},
		"2026/12/07/pivot":         {{ID: "dir"}},
		"handoffs/lead.md":         {{ID: "out1"}},
	}
	paths := []string{"2026/12/07/pivot/**"}
	cases := []struct {
		description string
		paths       []string
		post        model.Post
		calls       int
		refused     string
	}{
		{"reply on a path inside: sent", paths,
			model.Post{ReplyTo: "in1", Body: "x"}, 1, ""},
		{"resolve alone inside: PATCHed", paths,
			model.Post{ReplyTo: "in1", Resolve: true}, 1, ""},
		{"reply on a path outside: refused, nothing sent", paths,
			model.Post{ReplyTo: "out1", Body: "x"}, 0, "thread out1 is on handoffs/lead.md, outside this critic's paths [2026/12/07/pivot/**]"},
		{"resolve alone outside: refused, nothing sent", paths,
			model.Post{ReplyTo: "out1", Resolve: true}, 0, "thread out1 is on handoffs/lead.md, outside this critic's paths [2026/12/07/pivot/**]"},
		{"reply + resolve outside: refused before the reply", paths,
			model.Post{ReplyTo: "out1", Body: "x", Resolve: true}, 0, "thread out1 is on handoffs/lead.md, outside this critic's paths [2026/12/07/pivot/**]"},
		{"a sibling dir sharing the prefix: refused", paths,
			model.Post{ReplyTo: "near", Body: "x"}, 0, "thread near is on 2026/12/07/pivotal/x.md, outside this critic's paths [2026/12/07/pivot/**]"},
		{"the dir itself (not under it): refused", paths,
			model.Post{ReplyTo: "dir", Body: "x"}, 0, "thread dir is on 2026/12/07/pivot, outside this critic's paths [2026/12/07/pivot/**]"},
		{"a thread the read does not know: refused", paths,
			model.Post{ReplyTo: "gone", Body: "x"}, 0, "thread gone is not in team/notes"},
		{"an id with delimiters the read does not know: refused", paths,
			model.Post{ReplyTo: "a]b[c", Body: "x"}, 0, "thread a]b[c is not in team/notes"},
		{"no paths (every path): a reply anywhere is sent", nil,
			model.Post{ReplyTo: "out1", Body: "x"}, 1, ""},
		{"no paths: an unknown thread is still refused", nil,
			model.Post{ReplyTo: "gone", Resolve: true}, 0, "thread gone is not in team/notes"},
	}
	for _, c := range cases {
		w := &model.Critic{Name: "keel-notes", Mode: model.ModeKeel, Write: true, Keel: &model.KeelRef{Repo: repo, Paths: c.paths}}
		p := c.post
		p.PR, p.ByAria, p.ByRole = repo, aria, role
		wr := &fakeWriter{}
		sendPosts(context.Background(), &Client{T: threadsEndpoint{byPath}}, wr, w, map[string]*model.Post{"s1": &p})
		if len(wr.calls) != c.calls || p.Refused != c.refused || (c.refused == "" && p.Sent == nil && p.Resolved == "") {
			t.Errorf("%s: calls %d refused %q sent %+v resolved %q; want calls %d refused %q", c.description,
				len(wr.calls), p.Refused, p.Sent, p.Resolved, c.calls, c.refused)
		}
	}
}

// An unreadable thread list holds a resolve for retry (an error, not a refusal) and sends nothing.
func TestKeelUnreadableThreadsHoldsAResolveForRetry(t *testing.T) {
	wr := &fakeWriter{}
	p := &model.Post{PR: repo, ReplyTo: "t1", Resolve: true, ByAria: aria, ByRole: role}
	sendPosts(context.Background(), &Client{T: cannedEndpoint{}}, wr, keelCritic(), map[string]*model.Post{"c": p})
	if len(wr.calls) != 0 || p.Refused != "" || !strings.HasPrefix(p.Error, "read threads before posting: ") || p.Attempts != 0 {
		t.Fatalf("calls %d post %+v", len(wr.calls), p)
	}
}

// The plugin writes nothing for a new thread whose path is not canonical or is outside the critic's paths, whatever
// the core passed: the traversal row and its canonical-sibling control both make zero writes; inside, locate + post.
func TestKeelNewThreadOffTheGrantMakesNoWrite(t *testing.T) {
	cases := []struct {
		description, path string
		calls             int
		refused           string
	}{
		{"inside: located and posted", "2026/12/07/pivot/tree.md", 2, ""},
		{"traversal: no write", "2026/12/07/pivot/../other.md", 0, `path "2026/12/07/pivot/../other.md" is not canonical (relative, cleaned, no ./.. segments)`},
		{"control, canonical sibling: no write", "2026/12/07/other.md", 0, "path 2026/12/07/other.md is outside this critic's paths [2026/12/07/pivot/**]"},
	}
	for _, c := range cases {
		w := &model.Critic{Name: "keel-notes", Mode: model.ModeKeel, Write: true, Keel: &model.KeelRef{Repo: repo, Paths: []string{"2026/12/07/pivot/**"}}}
		wr := &fakeWriter{reply: map[string]string{"POST " + tpath: `{"id":"n1"}`, "POST " + lpath: `{"found":true,"rev":"r1"}`}}
		p := &model.Post{PR: repo, Path: c.path, Line: 1, Body: "x", ByAria: aria, ByRole: role}
		sendPosts(context.Background(), &Client{T: threadsEndpoint{map[string][]Thread{}}}, wr, w, map[string]*model.Post{"n": p})
		if len(wr.calls) != c.calls || p.Refused != c.refused {
			t.Errorf("%s: calls %d refused %q; want %d %q", c.description, len(wr.calls), p.Refused, c.calls, c.refused)
		}
	}
}
