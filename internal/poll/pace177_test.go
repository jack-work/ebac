package poll

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gluck/ebac/sdk/model"
)

// burst is the queue ledger-front flushed at 12-05 02:46Z (#177): 39 thread
// replies, 38 of them resolving their thread, in post-id (= written) order.
func burst() ([]string, map[string]*model.Post) {
	var order []string
	todo := map[string]*model.Post{}
	for i := 0; i < 39; i++ {
		id := fmt.Sprintf("20261205t024600z%02d", i)
		order = append(order, id)
		todo[id] = &model.Post{PR: "acme/widget#4242", ReplyTo: fmt.Sprintf("PRRT_%02d", i), Body: "routed", Resolve: i < 38}
	}
	return order, todo
}

func TestForgeWritesCountsWhatIsLeft(t *testing.T) {
	cases := []struct {
		name string
		p    model.Post
		want int
	}{
		{"reply", model.Post{Body: "x", ReplyTo: "t"}, 1},
		{"reply + resolve", model.Post{Body: "x", ReplyTo: "t", Resolve: true}, 2},
		{"reply + react + resolve", model.Post{Body: "x", ReplyTo: "t", React: "+1", Resolve: true}, 3},
		{"resolve only", model.Post{ReplyTo: "t", Resolve: true}, 1},
		{"sent, resolve left", model.Post{Body: "x", ReplyTo: "t", Resolve: true, Sent: &model.PostReceipt{URL: "u"}}, 1},
		{"reacted, nothing else", model.Post{ReplyTo: "t", React: "+1", Reacted: "now"}, 0},
		{"resolved, sent", model.Post{Body: "x", ReplyTo: "t", Resolve: true, Resolved: "now", Sent: &model.PostReceipt{URL: "u"}}, 0},
	}
	for _, c := range cases {
		if got := forgeWrites(&c.p); got != c.want {
			t.Errorf("%s: %d writes, want %d", c.name, got, c.want)
		}
	}
}

// The live burst: 77 writes queued, at most 10 go this round, the rest stay
// queued in written order and drain over the next rounds; nothing is refused.
func TestPaceWritesDrainsTheLiveBurstTenAtATime(t *testing.T) {
	order, todo := burst()
	w := &model.Critic{Name: "ledger-front", Mode: model.ModeReview, Write: true}
	held := paceWrites(w, order, todo)
	writes := 0
	for _, p := range todo {
		writes += forgeWrites(p)
	}
	if writes > MaxForgeWritesPerRound || writes < MaxForgeWritesPerRound-2 {
		t.Fatalf("%d writes go this round, want <= %d and no fewer than %d", writes, MaxForgeWritesPerRound, MaxForgeWritesPerRound-2)
	}
	if len(todo)+len(held) != 39 {
		t.Fatalf("%d go + %d held != 39: a post was dropped", len(todo), len(held))
	}
	for i, id := range order {
		_, goes := todo[id]
		if goes != (i < len(todo)) {
			t.Fatalf("post %d (%s) goes=%v: the first %d in written order must go, the rest wait", i, id, goes, len(todo))
		}
	}
	for i, id := range held {
		if id != order[len(todo)+i] {
			t.Fatalf("held[%d] = %s, want %s: held posts keep their order", i, id, order[len(todo)+i])
		}
	}
	// Drain: each next round takes the next ten writes; the whole queue goes in ceil(77/10) rounds.
	rounds := 1
	for len(held) > 0 {
		next := map[string]*model.Post{}
		_, all := burst()
		for _, id := range held {
			next[id] = all[id]
		}
		left := paceWrites(w, held, next)
		if len(left) >= len(held) {
			t.Fatalf("round %d: no progress (%d held)", rounds+1, len(left))
		}
		held = left
		rounds++
	}
	if rounds != 8 {
		t.Fatalf("the 77-write burst drained in %d rounds, want 8", rounds)
	}
}

// Under the cap nothing is held; a keel critic is never paced.
func TestPaceWritesHoldsNothingUnderTheCapOrOnKeel(t *testing.T) {
	order, todo := burst()
	order, small := order[:5], map[string]*model.Post{}
	for _, id := range order {
		small[id] = todo[id]
	}
	if held := paceWrites(&model.Critic{Name: "c", Mode: model.ModeReview}, order, small); len(held) != 0 || len(small) != 5 {
		t.Fatalf("10 writes held %d (left %d), want none held", len(held), len(small))
	}
	order, todo = burst()
	k := &model.Critic{Name: "k", Mode: model.ModeKeel, Keel: &model.KeelRef{Repo: "notes/captains-log"}}
	if held := paceWrites(k, order, todo); len(held) != 0 || len(todo) != 39 {
		t.Fatalf("keel critic: held %d, %d left, want none held", len(held), len(todo))
	}
}

// A held post's receipt says so, and is neither refused nor done: it stays queued.
func TestPacedReceiptKeepsThePostQueued(t *testing.T) {
	now := time.Date(2026, 12, 5, 2, 46, 0, 0, time.UTC)
	post := &model.Post{PR: "acme/widget#4242", ReplyTo: "t", Body: "x", Resolve: true}
	r := postReceipt(post, nil, false, PacedNote(now, 29), now)
	if r["paced"] == nil || !strings.Contains(string(r["paced"]), "held for the next round, 29 post(s)") {
		t.Fatalf("receipt %v: no paced note", r)
	}
	for _, k := range []string{"refused", "done_at", "error", "sent"} {
		if r[k] != nil {
			t.Fatalf("paced receipt carries %s: %s", k, r[k])
		}
	}
	if post.Terminal() {
		t.Fatal("a paced post is terminal")
	}
	if r := postReceipt(post, nil, false, "", now); r["paced"] != nil {
		t.Fatalf("an unpaced receipt carries paced: %s", r["paced"])
	}
}

// Held posts keep their place: once one post is held, every later post waits
// too, even one small enough to fit (no skipping ahead of the queue).
func TestPaceWritesNeverSkipsAhead(t *testing.T) {
	order := []string{"a", "b", "c", "d", "e", "f"}
	todo := map[string]*model.Post{
		"a": {ReplyTo: "t", Body: "x", Resolve: true},
		"b": {ReplyTo: "t", Body: "x", Resolve: true},
		"c": {ReplyTo: "t", Body: "x", Resolve: true},
		"d": {ReplyTo: "t", Body: "x", Resolve: true},
		"e": {ReplyTo: "t", Body: "x", React: "+1", Resolve: true}, // 3 writes: 8 + 3 > 10, held
		"f": {ReplyTo: "t", Body: "x"},                             // 1 write would fit, but e is ahead of it
	}
	held := paceWrites(&model.Critic{Name: "c", Mode: model.ModeReview}, order, todo)
	if strings.Join(held, ",") != "e,f" || len(todo) != 4 {
		t.Fatalf("held %v, %d go: want e,f held and a-d going", held, len(todo))
	}
}
