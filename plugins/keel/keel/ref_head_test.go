package keel

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// refHeadCase is one row of testdata/ref-head/cases.json. keel is the repo
// as keel answers it: each rev keel resolves (HEAD and refs) to its head and
// the doc's threads there, or a raw answer for a rev. op "refhead" asks the
// plugin for a ref's head; op "round" runs the review part of a round on the
// review keys, the stamped verdicts and the core's check. want_requests is
// every request line keel saw, in order ([] when the ref is refused first).
type refHeadCase struct {
	Name string                     `json:"name"`
	Op   string                     `json:"op"`
	Repo string                     `json:"repo"`
	Keel map[string]refHeadAnswer   `json:"keel"`
	Ref  string                     `json:"ref"`
	Doc  string                     `json:"doc"`
	Keys map[string]json.RawMessage `json:"keys"`
	Want refHeadWant                `json:"want"`
}

type refHeadAnswer struct {
	Head    string   `json:"head"`
	Open    []string `json:"open"`
	Settled []string `json:"resolved"`
	Raw     string   `json:"raw"`
}

type refHeadWant struct {
	Requests    []string        `json:"requests"`
	Head        string          `json:"head"`
	Error       string          `json:"error"`
	ReviewState json.RawMessage `json:"review_state"`
	ReviewError string          `json:"review_error"`
	Unset       []string        `json:"unset"`
}

// keelCleanPath is keel 0.5.2's gitx.CleanPath.
func keelCleanPath(p string) (string, bool) {
	p = strings.TrimPrefix(p, "/")
	c := path.Clean(p)
	if p == "" || c == "." || strings.HasPrefix(c, "../") || c == ".." || strings.Contains(c, "\x00") {
		return "", false
	}
	for _, seg := range strings.Split(c, "/") {
		if seg == ".git" {
			return "", false
		}
	}
	return c, true
}

// refHeadKeel serves keel's threads for one repo at a rev as keel 0.5.2
// does: an unknown rev is a 404 naming it; path and paths are split on
// commas, each cleaned, and the threads keyed by the cleaned path.
func refHeadKeel(t *testing.T, id string, k map[string]refHeadAnswer) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	reqs := []string{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.RequestURI())
		mu.Unlock()
		if r.URL.Path != "/api/r/"+id+"/threads" {
			http.Error(w, "no route", http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		rev := q.Get("rev")
		if rev == "" {
			rev = "HEAD"
		}
		a, ok := k[rev]
		if !ok {
			http.Error(w, fmt.Sprintf("unknown revision %q", rev), http.StatusNotFound)
			return
		}
		if a.Raw != "" {
			fmt.Fprint(w, a.Raw)
			return
		}
		paths := map[string][]Thread{}
		for _, p := range strings.Split(q.Get("paths")+","+q.Get("path"), ",") {
			if p == "" {
				continue
			}
			doc, ok := keelCleanPath(p)
			if !ok {
				http.Error(w, fmt.Sprintf("bad path %q", p), http.StatusBadRequest)
				return
			}
			for _, id := range a.Open {
				paths[doc] = append(paths[doc], Thread{ID: id, Anchor: &Anchor{File: doc, StartLine: 1}})
			}
			for _, id := range a.Settled {
				paths[doc] = append(paths[doc], Thread{ID: id, Resolved: true, Anchor: &Anchor{File: doc, StartLine: 1}})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"rev": a.Head, "paths": paths})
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
		return append([]string{}, reqs...)
	}
}

// A review is of a change: ebac reads the head of the review's ref (never
// HEAD), binds verdicts to (repo, ref, head), and a verdict at any other
// head or ref is stale.
func TestRefHeadFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "ref-head", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []refHeadCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			cl, reqs := refHeadKeel(t, ViewerID(c.Repo), c.Keel)
			w := model.Critic{Name: "rv-0001", FormID: "@00000000000000000000000000003f11", Mode: model.ModeKeel,
				Keel: &model.KeelRef{Repo: c.Repo}}
			switch c.Op {
			case "refhead":
				rep, err := (Plugin{Client: cl}).Handle(context.Background(),
					plugin.Request{Op: plugin.OpRefHead, Critic: w, Ref: c.Ref, Doc: c.Doc})
				switch {
				case c.Want.Error != "":
					if err == nil || !strings.Contains(err.Error(), c.Want.Error) {
						t.Errorf("refhead answered %+v, %v; want refused with %q", rep, err, c.Want.Error)
					}
				case err != nil:
					t.Errorf("refhead: %v", err)
				case rep.Rev != c.Want.Head:
					t.Errorf("head %q, want %q", rep.Rev, c.Want.Head)
				}
			case "round":
				rep := &plugin.Reply{}
				reviewRound(context.Background(), cl, rep, &w, &model.KeelState{}, c.Keys)
				got := rep.Set[keelcfg.ReviewStateKey]
				var gv, wv any
				_ = json.Unmarshal(got, &gv)
				_ = json.Unmarshal(c.Want.ReviewState, &wv)
				if !reflect.DeepEqual(gv, wv) {
					t.Errorf("review_state %s, want %s", got, c.Want.ReviewState)
				}
				var re string
				_ = json.Unmarshal(rep.Set["review_error"], &re)
				if re != c.Want.ReviewError {
					t.Errorf("review_error %q, want %q", re, c.Want.ReviewError)
				}
				if unset := append([]string{}, rep.Unset...); !reflect.DeepEqual(unset, append([]string{}, c.Want.Unset...)) {
					t.Errorf("unset %q, want %q", unset, c.Want.Unset)
				}
			default:
				t.Fatalf("op %q", c.Op)
			}
			if got := reqs(); !reflect.DeepEqual(got, c.Want.Requests) {
				t.Errorf("keel saw %q, want %q", got, c.Want.Requests)
			}
		})
	}
}
