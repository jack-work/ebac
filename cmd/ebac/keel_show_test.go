package main

import (
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func liveKeelCritic() *model.Critic {
	return &model.Critic{Name: "design-review", Mode: model.ModeKeel, Source: "keel-threads", Keel: &model.KeelRef{
		Repo: "jack/example-notes", Feed: true, WaitingOn: []string{"admin"}, Self: []string{"Reviewer"},
		Paths: []string{"2030/03/03/widget-design.md", "2030/03/04/widget-design-r2.md", "2030/03/05/widget-design-r6.md"},
	}, Runtime: model.Runtime{Keel: &model.KeelState{Cursor: 148, FeedStarted: true}}}
}

// The live critic: a feed critic keeps no seen counts, so show says where it
// is (cursor, threads on the form) instead of "0 comment(s) in 0 thread(s)",
// and names the bare entries that make it deaf.
func TestShowSaysWhereAFeedCriticIsAndWhatIsWrongWithItsNames(t *testing.T) {
	out := strings.Join(keelStateLines(liveKeelCritic(), 6), "\n")
	for _, want := range []string{"feed      cursor 148", "threads   6 on the form", `--waiting-on "admin" is not a nametag`, `--self "Reviewer" is not a nametag`} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "seen      ") {
		t.Errorf("a feed critic shows seen counts:\n%s", out)
	}

	w := liveKeelCritic()
	w.Keel.WaitingOn, w.Keel.Self = []string{"admin ⟩ admin"}, []string{"Reviewer ⟩ admin"}
	if out := strings.Join(keelStateLines(w, 6), "\n"); strings.Contains(out, "names") {
		t.Errorf("exact nametags flagged:\n%s", out)
	}

	w.Keel.Feed = false
	w.Runtime.Keel.Seen = map[string]string{"c1": "d"}
	w.Runtime.Keel.Resolved = map[string]bool{"t1": false}
	if out := strings.Join(keelStateLines(w, 6), "\n"); !strings.Contains(out, "seen      1 comment(s) in 1 thread(s)") {
		t.Errorf("a threads critic lost its seen line:\n%s", out)
	}
}
