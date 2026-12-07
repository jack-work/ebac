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
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// The fixtures are synthetic keel answers with the shape the ebac endpoint
// returns: {author "", mayWrite, paths, rev}, every thread with its anchor
// keys, origin and loc, comments signed "alias ⟩ account", and an events page
// from seq 116. Every body, quote, commit and path is made up.

const (
	adminTag     = "admin ⟩ admin"
	reviewerTag = "Reviewer ⟩ admin"

	headAtCreation = 145
)

var sixExactFiles = []string{
	"2030/03/03/widget-design.md",
	"2030/03/04/widget-design-r2.md",
	"2030/03/04/widget-design-r3.md",
	"2030/03/04/widget-design-r4.md",
	"2030/03/05/widget-design-r5.md",
	"2030/03/05/widget-design-r6.md",
}

var watchedThreads = map[string]string{
	"c0de0000000d": "2030/03/03/widget-design.md",
	"c0de00000010": "2030/03/03/widget-design.md",
	"c0de00000016": "2030/03/03/widget-design.md",
	"c0de00000019": "2030/03/05/widget-design-r5.md",
	"c0de0000001c": "2030/03/05/widget-design-r5.md",
	"c0de0000001f": "2030/03/05/widget-design-r5.md",
}

type liveKeel struct {
	mu      sync.Mutex
	threads []byte
	events  []json.RawMessage
	seqs    []int64
	visible int64
}

func loadLiveKeel(t *testing.T) *liveKeel {
	t.Helper()
	threads, err := os.ReadFile(filepath.Join("testdata", "synthetic", "keel-threads.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "synthetic", "keel-events.json"))
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	l := &liveKeel{threads: threads, events: page.Events, visible: headAtCreation}
	for _, e := range page.Events {
		var s struct{ Seq int64 }
		_ = json.Unmarshal(e, &s)
		l.seqs = append(l.seqs, s.Seq)
	}
	return l
}

func (l *liveKeel) addAdminCommentOnR5(t *testing.T) {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(l.threads, &answer); err != nil {
		t.Fatal(err)
	}
	for _, th := range answer["paths"].(map[string]any)["2030/03/05/widget-design-r5.md"].([]any) {
		th := th.(map[string]any)
		if th["id"] == "c0de00000019" {
			th["comments"] = append(th["comments"].([]any), map[string]any{"id": "c0deffff0001", "author": adminTag, "account": "admin", "alias": "admin",
				"body": "synthetic reply", "created": "2030-03-01T09:42:00.000Z"})
		}
	}
	b, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	l.threads = b
	l.events = append(l.events, json.RawMessage(`{"seq":149,"repo":"jack-example-notes","thread":"c0de00000019","comment":"c0deffff0001","kind":"comment.created","author":"admin","signed":"`+adminTag+`","path":"2030/03/05/widget-design-r5.md","at":"2030-03-01T09:42:00.000Z","bodySha256":"00"}`))
	l.seqs = append(l.seqs, 149)
}

func (l *liveKeel) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/threads"):
			_, _ = w.Write(l.threads)
		case strings.HasSuffix(r.URL.Path, "/events"):
			var after int64
			_, _ = fmt.Sscan(r.URL.Query().Get("after"), &after)
			out, next := []json.RawMessage{}, after
			for i, e := range l.events {
				if l.seqs[i] > after && l.seqs[i] <= l.visible {
					out, next = append(out, e), l.seqs[i]
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"repo": "jack-example-notes", "events": out, "next": next})
		default:
			w.WriteHeader(404)
		}
	})
}

func (l *liveKeel) client(t *testing.T) *Client {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "k.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(l.handler())
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return &Client{T: Endpoint{Socket: sock}}
}

func liveRef(paths []string, waiting, self string) *model.KeelRef {
	return &model.KeelRef{Repo: "jack/example-notes", Feed: true, Paths: paths, WaitingOn: []string{waiting}, Self: []string{self}}
}

func playRound(t *testing.T, cl *Client, w *model.Critic) *plugin.Reply {
	t.Helper()
	old := feedWait
	feedWait = 0
	t.Cleanup(func() { feedWait = old })
	w.Runtime.Round++
	rep, err := Plugin{Client: cl}.Handle(context.Background(), plugin.Request{Op: plugin.OpRound, Critic: *w, Seat: "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Error != "" {
		t.Fatalf("round error: %s", rep.Error)
	}
	*w = *rep.Critic
	return rep
}

func newLiveCritic(ref *model.KeelRef) *model.Critic {
	return &model.Critic{Name: "design-review", Mode: model.ModeKeel, Source: "keel-threads", FormID: "@0000000a", Keel: ref}
}

func indexedThreads(t *testing.T, rep *plugin.Reply) map[string]string {
	t.Helper()
	var index map[string]IndexEntry
	if err := json.Unmarshal(rep.Set["threads"], &index); err != nil {
		t.Fatalf("threads key: %v (%s)", err, rep.Set["threads"])
	}
	out := map[string]string{}
	for id, e := range index {
		out[id] = e.Path
	}
	return out
}

// The path filter reads the file a thread is keyed under, not the commit its
// anchor was made at: the 12-04 threads (anchored at badfa4a6, the answer at
// e616ba5) and the r5 ones (33139da7) are all indexed, however the globs are
// written. The feed critic keeps no seen counts: that is its design.
func TestKeelCriticFirstRoundIndexesEveryWatchedThread(t *testing.T) {
	for name, paths := range map[string][]string{
		"six exact files":        sixExactFiles,
		"year, month, day glob":  {"2030/*/*/widget-design*.md"},
		"any year glob":          {"*/*/*/widget-design*.md"},
		"exact plus later globs": {"2030/03/03/widget-design.md", "2030/03/0[45]/widget-design-r*.md"},
	} {
		t.Run(name, func(t *testing.T) {
			l := loadLiveKeel(t)
			w := newLiveCritic(liveRef(paths, adminTag, reviewerTag))
			rep := playRound(t, l.client(t), w)
			got := indexedThreads(t, rep)
			if len(got) != len(watchedThreads) {
				t.Fatalf("indexed %v, want %v", got, watchedThreads)
			}
			for id, p := range watchedThreads {
				if got[id] != p {
					t.Errorf("thread %s: indexed under %q, want %q", id, got[id], p)
				}
			}
			st := w.Runtime.Keel
			if !st.FeedStarted || st.Cursor != headAtCreation || len(st.Seen) != 0 || len(st.Resolved) != 0 {
				t.Errorf("feed state after the first round: %+v", st)
			}
			if len(rep.Events) != 0 || len(rep.Inbox) != 0 {
				t.Errorf("the baseline announced %d events, %d inbox items", len(rep.Events), len(rep.Inbox))
			}
		})
	}
}

func TestKeelCriticOnePathSeesOnlyItsThreads(t *testing.T) {
	l := loadLiveKeel(t)
	w := newLiveCritic(liveRef([]string{"2030/03/05/widget-design-r5.md"}, adminTag, reviewerTag))
	got := indexedThreads(t, playRound(t, l.client(t), w))
	var ids []string
	for id := range got {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if strings.Join(ids, ",") != "c0de00000019,c0de0000001c,c0de0000001f" {
		t.Fatalf("r5 only: %v", got)
	}
}

func TestKeelCriticAMiddleDoubleStarWatchesNothing(t *testing.T) {
	l := loadLiveKeel(t)
	w := newLiveCritic(liveRef([]string{"2030/**/widget-design*.md"}, adminTag, reviewerTag))
	if got := indexedThreads(t, playRound(t, l.client(t), w)); len(got) != 0 {
		t.Fatalf("path.Match takes ** for *, one segment: indexed %v", got)
	}
}

func wakesAndRecords(rep *plugin.Reply) (wakes, records int) {
	for _, e := range plugin.Unwire(rep.Events) {
		if e.Tier == model.TierWake {
			wakes++
		} else {
			records++
		}
	}
	return
}

// What the live critic was given (--waiting-on admin --self Reviewer) matches
// no comment: keel signs them "admin ⟩ admin" and "Reviewer ⟩ admin", and the
// feed compares nametags exactly. The seat's own replies come through as news
// and the owner's new comment never wakes it.
func TestKeelCriticBareNamesNeverWakeExactNametagsDo(t *testing.T) {
	for _, c := range []struct {
		name         string
		waiting      string
		self         string
		wakes, noted int
	}{
		{"bare names, as the live critic was made", "admin", "Reviewer", 0, 4},
		{"exact nametags", adminTag, reviewerTag, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := loadLiveKeel(t)
			cl := l.client(t)
			w := newLiveCritic(liveRef(sixExactFiles, c.waiting, c.self))
			playRound(t, cl, w)

			l.mu.Lock()
			l.addAdminCommentOnR5(t)
			l.visible = 149
			l.mu.Unlock()
			rep := playRound(t, cl, w)

			wakes, noted := wakesAndRecords(rep)
			if wakes != c.wakes || noted != c.noted {
				t.Errorf("wakes %d, recorded %d; want %d, %d: %+v", wakes, noted, c.wakes, c.noted, plugin.Unwire(rep.Events))
			}
			if w.Runtime.Keel.Cursor != 149 {
				t.Errorf("cursor %d, want 149", w.Runtime.Keel.Cursor)
			}
			if c.wakes == 1 {
				if it := rep.Inbox["keel-c0deffff0001"]; it.By != adminTag || it.Path != "2030/03/05/widget-design-r5.md" {
					t.Errorf("the woken item: %+v", it)
				}
			}
		})
	}
}
