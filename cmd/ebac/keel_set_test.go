package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func TestSetKeelWhoReplacesWhatIsGivenAndKeepsTheRest(t *testing.T) {
	w := liveKeelCritic()
	given := map[string]bool{"paths": true, "waiting-on": true, "self": true}
	if err := setKeelWho(w, given, "*/*/*/widget-design*.md", "admin ⟩ admin", "Reviewer ⟩ admin", ""); err != nil {
		t.Fatal(err)
	}
	k := w.Keel
	if strings.Join(k.Paths, "|") != "*/*/*/widget-design*.md" || strings.Join(k.WaitingOn, "|") != "admin ⟩ admin" || strings.Join(k.Self, "|") != "Reviewer ⟩ admin" {
		t.Fatalf("after set: %+v", k)
	}
	if k.Repo != "jack/example-notes" || !k.Feed {
		t.Fatalf("set touched the repo or the feed: %+v", k)
	}
	if w.Runtime.Keel == nil || w.Runtime.Keel.Cursor != 148 {
		t.Fatalf("set lost the feed cursor: %+v", w.Runtime.Keel)
	}

	if err := setKeelWho(w, map[string]bool{"paths": true}, "", "", "", ""); err != nil || len(w.Keel.Paths) != 0 {
		t.Fatalf("clearing paths: %v %+v", err, w.Keel)
	}
	if got := strings.Join(w.Keel.WaitingOn, "|"); got != "admin ⟩ admin" {
		t.Fatalf("paths alone changed waiting-on: %q", got)
	}
}

func TestSetKeelWhoRefusesWithoutChangingTheCritic(t *testing.T) {
	for _, c := range []struct {
		name  string
		given map[string]bool
		paths string
		wait  string
		self  string
		want  string
	}{
		{"bare waiting-on", map[string]bool{"waiting-on": true}, "", "admin", "", "not a nametag"},
		{"bare self", map[string]bool{"self": true}, "", "", "Reviewer", "not a nametag"},
		{"empty waiting-on", map[string]bool{"waiting-on": true}, "", "", "", "--waiting-on is required"},
		{"bad glob", map[string]bool{"paths": true}, "a/**/b", "", "", "** works only"},
	} {
		w := liveKeelCritic()
		before := *w.Keel
		err := setKeelWho(w, c.given, c.paths, c.wait, c.self, "")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if w.Keel.WaitingOn[0] != before.WaitingOn[0] || w.Keel.Self[0] != before.Self[0] || len(w.Keel.Paths) != len(before.Paths) {
			t.Errorf("%s: a refused set changed the critic: %+v", c.name, w.Keel)
		}
	}
	teams := &model.Critic{Name: "t", Source: "teams-chat"}
	if err := setKeelWho(teams, map[string]bool{"paths": true}, "x", "", "", ""); err == nil || !strings.Contains(err.Error(), "keel critics") {
		t.Errorf("a non-keel critic: %v", err)
	}
}

func TestSetNamesTheKeelFlagsWhenGivenNothing(t *testing.T) {
	err := cmdSet(context.Background(), globals{}, []string{"--critic", "x"})
	if err == nil || !strings.Contains(err.Error(), "--waiting-on") || !strings.Contains(err.Error(), "--paths") {
		t.Fatalf("%v", err)
	}
}

// The live critic: a feed critic keeps no seen counts, so show says where it
// is (cursor, threads on the form) instead of "0 comment(s) in 0 thread(s)",
// and names the bare entries that make it deaf.
