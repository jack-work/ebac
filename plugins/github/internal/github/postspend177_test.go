package github

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/forge/forgetest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// #177: a post op logs its forge spend like a round does, so the writes a
// batch costs (12-05 02:46Z: 88 points, no cost line) show in the journal.
func TestPostOpLogsItsWriteSpend(t *testing.T) {
	t.Setenv("EBAC_FAKE_LOG", filepath.Join(t.TempDir(), "calls"))
	gh := forgetest.FakeGH(t, "post-ok")
	pr := &model.PRState{Owner: "acme", Repo: "widget", Number: 4242, HeadSHA: "abc",
		Threads: map[string]*model.Thread{"PRRT_1": {ID: "PRRT_1"}, "PRRT_2": {ID: "PRRT_2"}}}
	snap := &model.Snapshot{PRs: map[model.PRKey]*model.PRState{"acme/widget#4242": pr}}
	posts := map[string]*model.Post{
		"a": {PR: "acme/widget#4242", ReplyTo: "PRRT_1", Body: "routed", Resolve: true},
		"b": {PR: "acme/widget#4242", ReplyTo: "PRRT_2", Body: "routed", Resolve: true},
	}
	rep, err := Plugin{GH: gh}.Handle(context.Background(), plugin.Request{Op: plugin.OpPost, Me: "jack",
		Critic: model.Critic{Name: "ledger-front", Mode: model.ModeReview, Write: true}, Snapshot: snap, Posts: posts})
	if err != nil {
		t.Fatal(err)
	}
	for id, p := range rep.Posts {
		if p.Sent == nil || p.Resolved == "" {
			t.Fatalf("post %s not sent+resolved: %+v", id, p)
		}
	}
	log := strings.Join(rep.Log, "\n")
	if !strings.Contains(log, "ledger-front: posts 2: graphql 4 call(s), 4 point(s), ? left") {
		t.Fatalf("post op log %q: want the critic's write spend (2 replies + 2 resolves = 4 points) and '? left' (writes never report what is left)", log)
	}
}
