package poll

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
	figform "github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/rpc"
)

type postKey map[string]map[string]any

// ageBox is a critic that may write, its form's post key, and what figaro says changed since the watermark.
type ageBox struct {
	t     *testing.T
	id    string
	fig   *figarotest.Angelus
	p     *Poller
	w     *model.Critic
	snap  *model.Snapshot
	posts postKey
	sent  []string
}

func newAgeBox(t *testing.T, posts postKey) *ageBox {
	b := &ageBox{t: t, id: figarotest.FormIDs(1)[0], fig: figarotest.New(t), posts: posts}
	b.w, b.snap = outboxCritic()
	b.w.FormID, b.w.Runtime.OutboxWatermark = b.id, 7
	b.p = &Poller{Out: io.Discard, Me: "jack", Fig: figaro.NewFigaro(b.fig.Sock), Plugins: plugin.InProc{"gh": func(_ context.Context, req plugin.Request) (*plugin.Reply, error) {
		for id, post := range req.Posts {
			b.sent = append(b.sent, id)
			post.Sent, post.Error = &model.PostReceipt{URL: "u", At: "now"}, ""
		}
		return &plugin.Reply{Posts: req.Posts}, nil
	}}}
	return b
}

func snapshotOf(posts postKey) figform.Snapshot {
	return figform.FromMap(map[string]json.RawMessage{"post": model.MustJSON(posts)})
}

// wrote says that the patch from before to the form's posts of now came since the watermark, as Commit makes it.
func (b *ageBox) wrote(before postKey) {
	patch := snapshotOf(b.posts).Diff(snapshotOf(before))
	b.fig.Since = map[string][]rpc.FormVersionedPatch{b.id: {{Version: 7, Patch: patch}}}
}

// round runs one flush and lands its receipts on the form, as the next delta.
func (b *ageBox) round() form.Receipts {
	b.t.Helper()
	b.fig.Forms = map[string]string{b.id: string(model.MustJSON(map[string]any{"post": b.posts}))}
	b.sent = nil
	acks := b.p.FlushOutbox(context.Background(), b.w, b.snap)
	next := postKey{}
	for id, fields := range b.posts {
		next[id] = map[string]any{}
		for k, v := range fields {
			next[id][k] = v
		}
		for k, v := range acks[id] {
			next[id][k] = v
		}
	}
	before := b.posts
	b.posts = next
	b.wrote(before)
	slices.Sort(b.sent)
	return acks
}

func (b *ageBox) held(id string) string {
	var p model.Post
	if err := json.Unmarshal(model.MustJSON(b.posts[id]), &p); err != nil {
		b.t.Fatal(err)
	}
	if p.Held != "" && (p.Terminal() || p.HeldAt == "") {
		b.t.Fatalf("a held post must be neither sent nor refused, and say since when: %s", model.MustJSON(b.posts[id]))
	}
	return p.Held
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

func idFrom(d time.Duration) string { return model.NewPostID(time.Now().Add(-d)) }

// The first rounds after an update, on the form the ebac before it left: its watermark, no time of its last look, and
// in the delta only its own last receipts. Nothing goes out, now or later. RED if an update sends last week's posts.
func TestTheFirstRoundAfterAnUpdateSendsNothingOld(t *testing.T) {
	raw, err := os.ReadFile("testdata/outbox-age/old-ebac.json")
	if err != nil {
		t.Fatal(err)
	}
	var old struct{ Before, After postKey }
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	b := newAgeBox(t, old.After)
	b.wrote(old.Before)
	var first []byte
	for round := 1; round <= 3; round++ {
		b.round()
		if len(b.sent) != 0 || b.held("failed") == "" || b.held("never-tried") == "" {
			t.Fatalf("round %d sent %v; the posts: %s", round, b.sent, model.MustJSON(b.posts))
		}
		if now := model.MustJSON(b.posts); round == 1 {
			first = now
		} else if string(now) != string(first) {
			t.Fatalf("round %d changed the receipts of held posts:\n%s\n%s", round, first, now)
		}
	}
	b.posts["new-own-id"] = map[string]any{"pr": "acme/widget#1", "body": "written after the update"}
	before := postKey{}
	for id, fields := range b.posts {
		if id != "new-own-id" {
			before[id] = fields
		}
	}
	b.wrote(before)
	if b.round(); !slices.Equal(b.sent, []string{"new-own-id"}) {
		t.Fatalf("after the first round a new post goes, and only that; sent %v", b.sent)
	}
}

// Which posts a round sends by itself, by what is known of their age.
func TestWhichPostsAreYoungEnough(t *testing.T) {
	const own = "own-id"
	young, old := idFrom(time.Hour), idFrom(3*24*time.Hour)
	post := func(extra ...string) map[string]any {
		m := map[string]any{"pr": "acme/widget#1", "body": "x"}
		for i := 0; i < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	hour, days := time.Hour, 3*24*time.Hour
	cases := []struct {
		description string
		posts       postKey
		before      postKey       // nil: nothing of a post changed since the watermark
		look        time.Duration // how long ago the outbox was last read; 0: not known
		edit        func(*ageBox)
		sent        []string
	}{
		{"own id, written since a look an hour ago: goes", postKey{own: post()}, postKey{}, hour, nil, []string{own}},
		{"own id, the first post of a form that had no post key: goes", postKey{own: post()}, nil, hour, func(b *ageBox) {
			first := snapshotOf(b.posts).Diff(figform.FromMap(nil))
			b.fig.Since = map[string][]rpc.FormVersionedPatch{b.id: {{Version: 7, Patch: first}}}
		}, []string{own}},
		{"own id, ebacd stopped for three days: held", postKey{own: post()}, postKey{}, days, nil, nil},
		{"own id, the last look not known: held", postKey{own: post()}, postKey{}, 0, nil, nil},
		{"own id, a last look in the future: held", postKey{own: post()}, postKey{}, -hour, nil, nil},
		{"own id, only a receipt changed: held", postKey{own: post("error", "e")}, postKey{own: post()}, hour, nil, nil},
		{"own id, held, its text edited by hand: goes, held no more", postKey{own: post("held", "h", "held_at", ago(days))},
			postKey{own: {"pr": "acme/widget#1", "body": "y", "held": "h", "held_at": ago(days)}}, hour, nil, []string{own}},
		{"own id that starts like a default one: goes", postKey{"p1": post()}, postKey{}, hour, nil, []string{"p1"}},
		{"default id, an hour old, nothing changed: goes", postKey{young: post("error", "e")}, nil, 0, nil, []string{young}},
		{"default id, three days old, nothing changed: held", postKey{old: post("error", "e")}, nil, hour, nil, nil},
		{"default id, written since the watermark, three days old: held", postKey{old: post()}, postKey{}, hour, nil, nil},
		{"id from the future: held", postKey{idFrom(-hour): post()}, nil, hour, nil, nil},
		{"at just under the limit: goes", postKey{own: post("at", ago(model.PostLife-time.Minute))}, nil, 0, nil, []string{own}},
		{"at just over the limit: held", postKey{own: post("at", ago(model.PostLife+time.Minute))}, nil, hour, nil, nil},
		{"at over the limit, though just written: held", postKey{own: post("at", ago(days))}, postKey{}, hour, nil, nil},
		{"at in the future, a clock that went back: held", postKey{own: post("at", ago(-hour))}, nil, hour, nil, nil},
		{"no delta, one old and one young: only the young", postKey{young: post(), old: post(), own: post()}, nil, hour, func(b *ageBox) { b.w.Runtime.OutboxWatermark = 0 }, []string{young}},
		{"a write of the whole post key proves none new: held", postKey{own: post()}, nil, hour, func(b *ageBox) {
			whole := figform.Patch{Object: &figform.ObjectPatch{Set: map[string]figform.Value{"post": figform.NewValue(model.MustJSON(b.posts))}}}
			b.fig.Since = map[string][]rpc.FormVersionedPatch{b.id: {{Version: 7, Patch: whole}}}
		}, nil},
		{"an old approval: held", postKey{old: post("event", "APPROVE")}, nil, hour, func(b *ageBox) {
			b.w.Mode, b.w.Approve, b.w.ApprovePRs, b.w.AutomatedMarkers = model.ModeReviewer, true, []string{"acme/widget#1@abc123"}, []string{"bot"}
		}, nil},
	}
	for _, c := range cases {
		b := newAgeBox(t, c.posts)
		if c.before != nil {
			b.wrote(c.before)
		}
		if c.look != 0 {
			b.w.Runtime.OutboxAt = time.Now().Add(-c.look)
		}
		if c.edit != nil {
			c.edit(b)
		}
		b.round()
		if !slices.Equal(b.sent, c.sent) {
			t.Errorf("%s: sent %v, want %v; the posts: %s", c.description, b.sent, c.sent, model.MustJSON(b.posts))
		}
		for id := range c.posts {
			if held := b.held(id) != ""; held == slices.Contains(c.sent, id) {
				t.Errorf("%s: post %s held %v", c.description, id, held)
			}
		}
	}
}

// A post without an age that a round took is tried again in the next ones, though they see no change of it: the look
// that bounded its age is kept as its at. It ends as held when that is a day old.
func TestAPostWithoutAnAgeIsRetried(t *testing.T) {
	b := newAgeBox(t, postKey{"own-id": {"pr": "acme/widget#1", "body": "x"}})
	b.wrote(postKey{})
	b.w.Runtime.OutboxAt = time.Now().Add(-time.Minute)
	saved := b.p.Plugins
	calls := 0
	b.p.Plugins = plugin.InProc{"gh": func(context.Context, plugin.Request) (*plugin.Reply, error) { calls++; return nil, io.ErrUnexpectedEOF }}
	b.round()
	b.round()
	if calls != 2 || b.held("own-id") != "" {
		t.Fatalf("%d tries in two rounds; the post: %s", calls, model.MustJSON(b.posts))
	}
	b.p.Plugins = saved
	b.posts["own-id"]["at"] = ago(model.PostLife + time.Minute)
	if b.round(); len(b.sent) != 0 || b.held("own-id") == "" {
		t.Fatalf("a day later: sent %v; the post: %s", b.sent, model.MustJSON(b.posts))
	}
}

// A held post is sent by the one command on its receipt: it sets the at of that same post. Run again it sends nothing
// more, and on a post that is gone it sends nothing.
func TestTheCommandOfAHeldPostSendsItOnce(t *testing.T) {
	b := newAgeBox(t, postKey{"p": {"pr": "acme/widget#1", "body": "x", "at": ago(3 * 24 * time.Hour)}})
	b.round()
	command := `figaro set --id ` + b.id + ` post.p.at "$(date -u +%FT%TZ)"`
	if held := b.held("p"); len(b.sent) != 0 || !strings.HasSuffix(held, ": "+command) {
		t.Fatalf("sent %v, held %q, want it to end in %q", b.sent, held, command)
	}
	run := func(id string) {
		before := postKey{}
		for id, fields := range b.posts {
			before[id] = fields
		}
		b.posts[id] = map[string]any{"at": ago(0)}
		for k, v := range before[id] {
			if k != "at" {
				b.posts[id][k] = v
			}
		}
		b.wrote(before)
	}
	run("p")
	if b.round(); !slices.Equal(b.sent, []string{"p"}) || b.held("p") != "" {
		t.Fatalf("sent %v, want p, held no more: %s", b.sent, model.MustJSON(b.posts))
	}
	for _, id := range []string{"p", "gone"} {
		run(id)
		if b.round(); len(b.sent) != 0 || b.held(id) != "" {
			t.Fatalf("the command on %s: sent %v; the posts: %s", id, b.sent, model.MustJSON(b.posts))
		}
	}
}

// A held post whose marker is on its pull request went out and is told as sent.
func TestAHeldPostThatLandedIsToldAsSent(t *testing.T) {
	b := newAgeBox(t, postKey{"p": {"pr": "acme/widget#1", "body": "x", "error": "timeout"}})
	b.snap.PRs["acme/widget#1"].Comments["IC1"] = &model.Comment{ID: "IC1", Author: "jack", URL: "landed", Body: "x " + model.PostMarker(b.w.Name, "p")}
	if acks := b.round(); len(b.sent) != 0 || b.held("p") != "" || acks["p"]["sent"] == nil {
		t.Fatalf("sent %v; the post: %s", b.sent, model.MustJSON(b.posts))
	}
}
