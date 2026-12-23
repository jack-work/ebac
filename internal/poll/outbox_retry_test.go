package poll

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// A post whose round failed is tried again in every later round, also when the form did not change in between: the same
// error twice is no write on it. RED if a round takes only the posts of the form's changes.
func TestAPostIsRetriedThoughItsErrorRepeats(t *testing.T) {
	id := figarotest.FormIDs(1)[0]
	a := figarotest.New(t)
	w, snap := outboxCritic()
	w.FormID = id
	calls := 0
	p := &Poller{Out: io.Discard, Me: "jack", Fig: figaro.NewFigaro(a.Sock), Plugins: plugin.InProc{"gh": func(_ context.Context, req plugin.Request) (*plugin.Reply, error) {
		calls++
		if calls < 4 {
			return nil, errors.New("no route")
		}
		for _, post := range req.Posts {
			post.Sent = &model.PostReceipt{URL: "u", At: "now"}
		}
		return &plugin.Reply{Posts: req.Posts}, nil
	}}}
	form := map[string]json.RawMessage{"pr": model.MustJSON("acme/widget#1"), "body": model.MustJSON("x"), "at": model.MustJSON(time.Now().UTC().Format(time.RFC3339))}
	for round := 1; round <= 5; round++ {
		a.Forms = map[string]string{id: string(model.MustJSON(map[string]any{"post": map[string]any{"p1": form}}))}
		for k, v := range p.FlushOutbox(context.Background(), w, snap)["p1"] {
			form[k] = v
		}
	}
	if calls != 4 || len(form["sent"]) == 0 {
		t.Fatalf("%d calls in five rounds, want 4 (three fail, the fourth sends, the fifth has nothing to do); the post: %s", calls, model.MustJSON(form))
	}
}

// Unfinished posts, in order: those without an error first. RED if ten failing posts can hold back a new one for good.
func TestUnfinishedPostsWithoutAnErrorGoFirst(t *testing.T) {
	posts := map[string]*model.Post{
		"a-failed": {Body: "x", Error: "no route"}, "b-new": {Body: "x"}, "c-new": {Body: "x"}, "gone": nil,
		"sent": {Body: "x", Sent: &model.PostReceipt{}}, "refused": {Body: "x", Refused: "no"}, "given-up": {Body: "x", Attempts: 5, Error: "e"},
	}
	if got, want := unfinished(posts), []string{"b-new", "c-new", "a-failed"}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
