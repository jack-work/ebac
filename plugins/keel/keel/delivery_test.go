package keel

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// deliveryCase is one row of testdata/delivery/cases.json: a keel critic, the
// keys the core hands its round, the threads before and after, what keel
// answers for the ref's head, whether the round wakes the seat, and the
// wake text the round's events give.
type deliveryCase struct {
	Name    string                     `json:"name"`
	Critic  json.RawMessage            `json:"critic"`
	Round   int                        `json:"round"`
	Keys    map[string]json.RawMessage `json:"keys"`
	Before  map[string][]fixtureThread `json:"before"`
	After   map[string][]fixtureThread `json:"after"`
	Head    string                     `json:"head"`
	HeadErr string                     `json:"head_error"`
	Wake    *bool                      `json:"wake"`
	Want    []string                   `json:"want"`
}

type fixtureThread struct {
	ID       string           `json:"id"`
	Resolved bool             `json:"resolved"`
	Comments []fixtureComment `json:"comments"`
}

type fixtureComment struct {
	ID   string `json:"id"`
	By   string `json:"by"`
	Body string `json:"body"`
}

func fixtureThreads(in map[string][]fixtureThread) map[string][]Thread {
	out := map[string][]Thread{}
	for p, ts := range in {
		for _, ft := range ts {
			var cs []Comment
			for _, c := range ft.Comments {
				cs = append(cs, cm(c.ID, c.By, c.Body))
			}
			t := th(ft.ID, ft.Resolved, cs...)
			t.Anchor = &Anchor{File: p, StartLine: 1}
			out[p] = append(out[p], t)
		}
	}
	return out
}

// Every wake names the critic, repo and doc, the round and the revision it
// read, the open threads and review_state, and the woken side's next step.
func TestWakeDeliveryFixture(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "delivery", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []deliveryCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	old, oldHead := feedWait, RefHead
	feedWait = 0
	t.Cleanup(func() { feedWait, RefHead = old, oldHead })
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var f *fakeKeel
			RefHead = func(_ context.Context, _ *Client, _, _, doc string) (string, []Thread, error) {
				if c.HeadErr != "" {
					return "", nil, errors.New(c.HeadErr)
				}
				f.mu.Lock()
				defer f.mu.Unlock()
				return c.Head, f.threads[doc], nil
			}
			var w model.Critic
			if err := json.Unmarshal(c.Critic, &w); err != nil {
				t.Fatal(err)
			}
			w.Mode, w.Source, w.FormID = model.ModeKeel, "keel-threads", "@0000000000000000000000000000d311"
			f = &fakeKeel{threads: fixtureThreads(c.Before)}
			pl := Plugin{Client: unixKeel(t, f)}
			ctx := context.Background()
			rep, err := pl.Handle(ctx, plugin.Request{Op: plugin.OpRound, Critic: w, Keys: c.Keys})
			if err != nil || rep.Error != "" {
				t.Fatalf("baseline round: %v %s", err, rep.Error)
			}
			w = *rep.Critic
			f.mu.Lock()
			f.threads = fixtureThreads(c.After)
			f.mu.Unlock()
			w.Runtime.Round = c.Round
			rep, err = pl.Handle(ctx, plugin.Request{Op: plugin.OpRound, Critic: w, Keys: c.Keys})
			if err != nil || rep.Error != "" {
				t.Fatalf("round: %v %s", err, rep.Error)
			}
			if c.Wake == nil {
				t.Fatal("the row states no wake")
			}
			woke := false
			for _, e := range rep.Events {
				woke = woke || e.Tier == model.TierWake
			}
			if woke != *c.Wake {
				t.Errorf("wake %v, want %v (events %+v)", woke, *c.Wake, rep.Events)
			}
			w = *rep.Critic
			br, err := pl.Handle(ctx, plugin.Request{Op: plugin.OpBrief, Critic: w, Pending: rep.Events})
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Join(c.Want, "\n") + "\n"
			if br.Brief != want {
				t.Errorf("wake text:\n got: %q\nwant: %q", br.Brief, want)
			}
		})
	}
}
