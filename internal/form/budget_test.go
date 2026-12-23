package form

import (
	"context"
	"encoding/json"
	"github.com/jack-work/ebac/internal/livetest"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

func TestInboxKeepsOthersCutsAndEvictsOldest(t *testing.T) {
	_, snap := outboxCritic()
	pr := snap.PRs["acme/widget#1"]
	pr.Comments["IC1"] = &model.Comment{ID: "IC1", Author: "amy", URL: "u1", Body: strings.Repeat("é", 1500)}
	pr.Comments["IC2"] = &model.Comment{ID: "IC2", Author: "jack", URL: "u2", Body: "mine"}
	ev := []model.Event{{Kind: model.EvPRCommentNew, PR: pr.Key, Comment: "IC1"}, {Kind: model.EvPRCommentNew, PR: pr.Key, Comment: "IC2"}}
	got := model.InboxItems(snap, ev, "jack", time.Unix(0, 0))
	if _, mine := got["IC2"]; mine || len(got) != 1 {
		t.Fatalf("inbox %v; want only amy's comment", got)
	}
	it := got["IC1"]
	if !it.Cut || len(it.Body) > model.InboxItemBytes+len("…") || !strings.HasSuffix(it.Body, "…") || !json.Valid(model.MustJSON(it.Body)) {
		t.Fatalf("cut: %v, %d bytes", it.Cut, len(it.Body))
	}

	fresh := map[string]model.InboxItem{}
	for i := 0; i < 30; i++ {
		id := string(rune('A'+i%26)) + string(rune('a'+i/26))
		fresh[id] = model.InboxItem{PR: "p", By: "amy", At: time.Unix(int64(i), 0).UTC().Format(time.RFC3339), Body: strings.Repeat("x", 1900)}
	}
	box := mergeInbox(nil, fresh)
	if n := len(model.MustJSON(box)); n > inboxBytes {
		t.Fatalf("inbox is %d B, over %d", n, inboxBytes)
	}
	if _, ok := box["Aa"]; ok {
		t.Fatal("the oldest item survived eviction")
	}
	if _, ok := box["Db"]; !ok {
		t.Fatal("the newest item was evicted")
	}
}

func TestPrunePostsKeepsUnfinishedAndRecent(t *testing.T) {
	now := time.Date(2026, 10, 21, 2, 0, 0, 0, time.UTC)
	posts := map[string]json.RawMessage{
		"open":   model.MustJSON(map[string]any{"pr": "a/b#1", "body": "x"}),
		"recent": model.MustJSON(map[string]any{"pr": "a/b#1", "body": "x", "sent": map[string]string{"url": "u"}, "done_at": now.Add(-10 * time.Minute).Format(time.RFC3339)}),
		"old":    model.MustJSON(map[string]any{"pr": "a/b#1", "body": "x", "sent": map[string]string{"url": "u"}, "done_at": now.Add(-2 * time.Hour).Format(time.RFC3339)}),
		"legacy": model.MustJSON(map[string]any{"pr": "a/b#1", "body": "x", "refused": "no"}),
		"bare":   model.MustJSON(map[string]any{"at": now.Format(time.RFC3339)}),
	}
	if !prunePosts(posts, now) {
		t.Fatal("nothing pruned")
	}
	for id, want := range map[string]bool{"open": true, "recent": true, "old": false, "legacy": false, "bare": false} {
		if _, ok := posts[id]; ok != want {
			t.Errorf("%s present=%v, want %v", id, ok, want)
		}
	}
	if _, has := model.ObjectOf(posts["open"])["body"]; !has {
		t.Error("an unfinished post lost its body")
	}
	recent := model.ObjectOf(posts["recent"])
	if _, has := recent["body"]; has {
		t.Error("a finished post kept its body")
	}
	for _, k := range []string{"pr", "sent", "done_at"} {
		if _, has := recent[k]; !has {
			t.Errorf("a finished post lost its %s", k)
		}
	}
	var p model.Post
	if err := json.Unmarshal(posts["recent"], &p); err != nil || !p.Terminal() {
		t.Errorf("a stripped post is no longer terminal (would be posted again): %v", err)
	}
	if prunePosts(posts, now) {
		t.Error("a second prune changed an already-stripped form")
	}
}

// A post that ended without being sent keeps its text for two days, since the form is the only place that has it. Past
// the byte limit the oldest lose theirs, and say so for thirty days. RED if a refused post loses its text while its
// receipt says to queue it again, or if a text goes in silence.
func TestAnUnsentPostKeepsItsText(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	post := func(age time.Duration, body string, extra map[string]any) json.RawMessage {
		m := map[string]any{"pr": "a/b#1", "done_at": now.Add(-age).Format(time.RFC3339)}
		if body != "" {
			m["body"] = body
		}
		for k, v := range extra {
			m[k] = v
		}
		return model.MustJSON(m)
	}
	refused, given := map[string]any{"refused": "no"}, map[string]any{"attempts": 5, "error": "no route"}
	sentThenRefused := map[string]any{"sent": map[string]string{"url": "u"}, "refused": "resolve refused"}
	dropped := map[string]any{"refused": "no; its text was dropped", "text_dropped": true}
	big := strings.Repeat("x", 20*1024)
	const whole, stripped, told = "whole", "stripped", "told"
	for _, c := range []struct {
		description string
		posts       map[string]json.RawMessage
		want        map[string]string
	}{
		{"refused an hour ago", map[string]json.RawMessage{"p": post(time.Hour, "text", refused)}, map[string]string{"p": whole}},
		{"given up an hour ago", map[string]json.RawMessage{"p": post(time.Hour, "text", given)}, map[string]string{"p": whole}},
		{"refused two days ago: gone", map[string]json.RawMessage{"p": post(48*time.Hour, "text", refused)}, nil},
		{"its text was sent, then the resolve refused", map[string]json.RawMessage{"p": post(time.Minute, "text", sentThenRefused)}, map[string]string{"p": stripped}},
		{"three of 20 KB: the oldest loses its text and says so", map[string]json.RawMessage{
			"new": post(time.Minute, big, refused), "mid": post(time.Hour, big, refused), "old": post(2*time.Hour, big, refused)},
			map[string]string{"new": whole, "mid": whole, "old": told}},
		{"three of 20 KB that ended in the same second: the smallest id, the oldest, loses its text", map[string]json.RawMessage{
			"p1": post(time.Hour, big, refused), "p2": post(time.Hour, big, refused), "p3": post(time.Hour, big, refused)},
			map[string]string{"p1": told, "p2": whole, "p3": whole}},
		{"one of 60 KB does not fit, the older small one stays", map[string]json.RawMessage{
			"new": post(time.Minute, strings.Repeat("x", 60*1024), refused), "old": post(time.Hour, "text", refused)}, map[string]string{"new": told, "old": whole}},
		{"told a week ago that its text was dropped", map[string]json.RawMessage{"p": post(7*24*time.Hour, "", dropped)}, map[string]string{"p": told}},
		{"told a month ago: gone", map[string]json.RawMessage{"p": post(30*24*time.Hour, "", dropped)}, nil},
	} {
		prunePosts(c.posts, now)
		if len(c.posts) != len(c.want) {
			t.Errorf("%s: %d posts left, want %d", c.description, len(c.posts), len(c.want))
		}
		for id, want := range c.want {
			var p model.Post
			if err := json.Unmarshal(c.posts[id], &p); err != nil {
				t.Errorf("%s: post %s: %v", c.description, id, err)
				continue
			}
			got := stripped
			switch {
			case p.HasBody():
				got = whole
			case strings.Contains(p.Refused, "its text was dropped"):
				got = told
			}
			if got != want || !p.Terminal() {
				t.Errorf("%s: post %s is %s, want %s: %.200s", c.description, id, got, want, c.posts[id])
			}
		}
	}
}

// A held post waits for a person: it stays whole for thirty days, under the same byte limit, and is then gone.
func TestAHeldPostStaysAMonth(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	held := func(age time.Duration, body string) json.RawMessage {
		return model.MustJSON(map[string]any{"pr": "a/b#1", "body": body, "held": "too old", "held_at": now.Add(-age).Format(time.RFC3339)})
	}
	const day = 24 * time.Hour
	posts := map[string]json.RawMessage{"week": held(7*day, "text"), "month": held(30*day, "text"), "big": held(day, strings.Repeat("x", 60*1024)),
		"half": model.MustJSON(map[string]any{"pr": "a/b#1", "body": "text", "resolve": true, "sent": map[string]string{"url": "u"}, "held": "too old", "held_at": now.Format(time.RFC3339)})}
	prunePosts(posts, now)
	if half := model.ObjectOf(posts["half"]); half["body"] != nil || half["held"] == nil {
		t.Errorf("its text was sent, its resolve is held: %s", posts["half"])
	}
	var week, big model.Post
	if err := json.Unmarshal(posts["week"], &week); err != nil || week.Body != "text" || week.Held == "" {
		t.Errorf("a week: %s (%v)", posts["week"], err)
	}
	if posts["month"] != nil {
		t.Errorf("a month: %s", posts["month"])
	}
	if err := json.Unmarshal(posts["big"], &big); err != nil || big.HasBody() || big.Held != "" || !strings.Contains(big.Refused, "its text was dropped") {
		t.Errorf("over the limit: %.200s (%v)", posts["big"], err)
	}
}

func TestPostKeepIsFifteenMinutes(t *testing.T) {
	now := time.Date(2026, 10, 21, 2, 0, 0, 0, time.UTC)
	posts := map[string]json.RawMessage{
		"16m": model.MustJSON(map[string]any{"pr": "a/b#1", "sent": map[string]string{"url": "u"}, "done_at": now.Add(-16 * time.Minute).Format(time.RFC3339)}),
		"14m": model.MustJSON(map[string]any{"pr": "a/b#1", "sent": map[string]string{"url": "u"}, "done_at": now.Add(-14 * time.Minute).Format(time.RFC3339)}),
	}
	prunePosts(posts, now)
	if _, ok := posts["16m"]; ok {
		t.Error("a post finished 16 min ago survived")
	}
	if _, ok := posts["14m"]; !ok {
		t.Error("a post finished 14 min ago was dropped")
	}
}

// Ops's control for the guard: a write leaving the state at 191 KB lands,
// one at 193 KB is refused, loudly, and the form keeps its last good state.
func TestLiveBudgetGuardControl(t *testing.T) {
	f := liveOrSkip(t)
	ctx := context.Background()
	st, _ := NewStore(f)
	id, err := f.FormNew(ctx, "ebac-livetest-budget")
	if err != nil {
		t.Fatal(err)
	}
	livetest.Remove(t, f, id)
	fill := func(total int) error {
		return st.Commit(ctx, id, func(cur map[string]json.RawMessage, _ EbacState) (map[string]json.RawMessage, []string) {
			base := 0
			for k, v := range cur {
				if k != "filler" {
					base += len(k) + len(v) + 4
				}
			}
			n := total - base - len(`"filler":""`) - 2
			return map[string]json.RawMessage{"filler": model.MustJSON(strings.Repeat("x", n))}, nil
		})
	}
	size := func() int {
		fr, err := st.ReadForm(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(fr.Snap)
		return len(b)
	}
	if err := fill(191 * 1024); err != nil {
		t.Fatalf("191 KB write refused: %v", err)
	}
	landed := size()
	if landed < 190*1024 || landed > FormStateBudget {
		t.Fatalf("positive control: state is %d B after the 191 KB write", landed)
	}
	err = fill(193 * 1024)
	if err == nil || !strings.Contains(err.Error(), "over the 196608 B budget") {
		t.Fatalf("193 KB write: %v; want a refusal naming the budget", err)
	}
	if got := size(); got != landed {
		t.Fatalf("a refused write changed the form: %d -> %d B", landed, got)
	}
	t.Logf("191 KB: landed at %d B; 193 KB: %v", landed, err)
}
