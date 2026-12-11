package keel

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// branchCase is one row of testdata/default-branch/cases.json: a keel repo
// (its HEAD branch and each branch's commits, newest first, with the paths
// each touches), and either a doc whose revision ebac reads (the request
// line keel sees and the revision answered) or a post on a line (the rev
// ebac asks locate for and the rev the new thread is anchored at).
type branchCase struct {
	Name     string     `json:"name"`
	Op       string     `json:"op"`
	Repo     string     `json:"repo"`
	Keel     branchKeel `json:"keel"`
	Doc      string     `json:"doc"`
	WantReq  string     `json:"want_request"`
	WantRev  string     `json:"want_rev"`
	WantErr  string     `json:"want_error"`
	PostLine *struct {
		Path string `json:"path"`
		Line int    `json:"line"`
	} `json:"post"`
	WantLocateRev string `json:"want_locate_rev"`
	WantThreadRev string `json:"want_thread_rev"`
}

type branchKeel struct {
	Head     string                    `json:"head"`
	Branches map[string][]branchCommit `json:"branches"`
}

type branchCommit struct {
	SHA   string   `json:"sha"`
	Paths []string `json:"paths"`
}

// resolve is keel's: no rev is HEAD, HEAD is the repo's default branch, a
// branch name is that branch, anything else (an unborn HEAD included) is
// keel's 404 naming the rev asked.
func (k branchKeel) resolve(rev string) ([]branchCommit, error) {
	if rev == "" {
		rev = "HEAD"
	}
	name := rev
	if name == "HEAD" {
		name = k.Head
	}
	cs, ok := k.Branches[name]
	if !ok || len(cs) == 0 {
		return nil, fmt.Errorf("unknown revision %q", rev)
	}
	return cs, nil
}

func (k branchKeel) log(rev, path string, n int) ([]Commit, error) {
	cs, err := k.resolve(rev)
	if err != nil {
		return nil, err
	}
	var out []Commit
	for _, c := range cs {
		for _, p := range c.Paths {
			if p == path && len(out) < n {
				out = append(out, Commit{SHA: c.SHA, Author: "author", Time: 1, Subject: "edit"})
			}
		}
	}
	return out, nil
}

// branchReads serves keel's log and threads for one repo over a unix socket
// and records each request line as keel sees it.
func branchReads(t *testing.T, k branchKeel, id string) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var reqs []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case "/api/r/" + id + "/log":
			q := r.URL.Query()
			n, _ := strconv.Atoi(q.Get("n"))
			cs, err := k.log(q.Get("rev"), q.Get("path"), n)
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(cs)
		case "/api/r/" + id + "/threads":
			fmt.Fprint(w, `{"rev":"x","paths":{}}`)
		default:
			http.Error(w, "no route", http.StatusNotFound)
		}
	})
	sock := filepath.Join(t.TempDir(), "k.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return &Client{T: Endpoint{Socket: sock}}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), reqs...)
	}
}

// branchWriter answers locate and new threads the way keel does for k.
type branchWriter struct {
	k      branchKeel
	base   string
	locate []string
	thread []string
}

func (b *branchWriter) Write(_ context.Context, method, path, _, _ string, body []byte) (int, []byte, error) {
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	rev, _ := m["rev"].(string)
	switch {
	case method == "POST" && path == b.base+"/locate":
		b.locate = append(b.locate, rev)
		cs, err := b.k.resolve(rev)
		if err != nil {
			return 404, []byte(err.Error()), nil
		}
		return 200, []byte(`{"found":true,"rev":"` + cs[0].SHA + `"}`), nil
	case method == "POST" && path == b.base+"/threads":
		b.thread = append(b.thread, rev)
		return 200, []byte(`{"id":"t-new"}`), nil
	}
	return 404, []byte("no route"), nil
}

// ebac reads a doc's revision, and anchors a new thread, on the repo's own
// default branch: a master repo and a main repo both resolve.
func TestDefaultBranchFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "default-branch", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []branchCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			cl, reqs := branchReads(t, c.Keel, ViewerID(c.Repo))
			w := model.Critic{Name: "rv-0001", Mode: model.ModeKeel, Write: true, Keel: &model.KeelRef{Repo: c.Repo}}
			switch c.Op {
			case "docrev":
				rep, err := (Plugin{Client: cl}).Handle(context.Background(), plugin.Request{Op: plugin.OpDocRev, Critic: w, Doc: c.Doc})
				switch {
				case c.WantErr != "":
					if err == nil || !strings.Contains(err.Error(), c.WantErr) {
						t.Errorf("docrev answered %+v, %v; want refused with %q", rep, err, c.WantErr)
					}
				case err != nil:
					t.Errorf("docrev: %v", err)
				case rep.Rev != c.WantRev:
					t.Errorf("rev %q, want %q", rep.Rev, c.WantRev)
				}
				if got := strings.Join(reqs(), " "); got != c.WantReq {
					t.Errorf("keel saw %q, want %q", got, c.WantReq)
				}
			case "post":
				wr := &branchWriter{k: c.Keel, base: writePath(c.Repo)}
				p := &model.Post{PR: c.Repo, Path: c.PostLine.Path, Line: c.PostLine.Line, Body: "finding",
					ByAria: aria, ByRole: role}
				if _, err := (Plugin{Client: cl, Writer: wr}).Handle(context.Background(),
					plugin.Request{Op: plugin.OpPost, Critic: w, Posts: map[string]*model.Post{"p1": p}}); err != nil {
					t.Fatalf("post: %v", err)
				}
				if p.Sent == nil || p.Error != "" || p.Refused != "" {
					t.Errorf("not sent: error %q refused %q", p.Error, p.Refused)
				}
				if len(wr.locate) != 1 || wr.locate[0] != c.WantLocateRev {
					t.Errorf("locate asked at %q, want [%s]", wr.locate, c.WantLocateRev)
				}
				if len(wr.thread) != 1 || wr.thread[0] != c.WantThreadRev {
					t.Errorf("thread anchored at %q, want [%s]", wr.thread, c.WantThreadRev)
				}
			default:
				t.Fatalf("op %q", c.Op)
			}
		})
	}
}
