package poll

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
	"github.com/jack-work/ebac/sdk/trigger"
)

type spendCaller struct{ rep *plugin.Reply }

func (c spendCaller) Call(context.Context, string, plugin.Request) (*plugin.Reply, error) {
	// Through the wire, as a plugin process answers.
	b, _ := json.Marshal(c.rep)
	var r plugin.Reply
	_ = json.Unmarshal(b, &r)
	return &r, nil
}

// Every plugin call hands its reported spend to OnSpend (ebacd settles the budget with it); a reply with none
// calls nothing; a hand poll (OnSpend nil) is unaffected. RED if call() stops forwarding Spend.
func TestCallForwardsTheRoundsSpend(t *testing.T) {
	w := &model.Critic{Name: "author-jack", Source: "github-author"}
	sp := []model.Spend{{Limit: "graphql", N: 3, Remaining: 4100}, {Limit: "rest", N: 2, Remaining: -1}}
	var got [][]model.Spend
	p := &Poller{Plugins: spendCaller{&plugin.Reply{Spend: sp}}, OnSpend: func(s []model.Spend) { got = append(got, s) }}
	if _, err := p.call(context.Background(), w, plugin.Request{Op: plugin.OpRound}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0]) != 2 || got[0][0] != sp[0] || got[0][1] != sp[1] {
		t.Fatalf("forwarded %+v, want %+v", got, sp)
	}
	got = nil
	p.Plugins = spendCaller{&plugin.Reply{}}
	if _, err := p.call(context.Background(), w, plugin.Request{Op: plugin.OpRound}); err != nil || got != nil {
		t.Fatalf("a reply without spend forwarded %+v (%v)", got, err)
	}
	p.OnSpend, p.Plugins = nil, spendCaller{&plugin.Reply{Spend: sp}}
	if _, err := p.call(context.Background(), w, plugin.Request{Op: plugin.OpRound}); err != nil {
		t.Fatalf("hand poll: %v", err)
	}
}

// A form that claims write never authorizes a post once the overlay says read-only (positive control: write=true
// does). RED if Authorize trusts a form value (it reads the critic after Trusted/Authority overlay).
func TestAuthorizeReadsTheOverlaidWrite(t *testing.T) {
	post := &model.Post{PR: "a/b#1", Body: "x"}
	ro := &model.Critic{Name: "c", Mode: model.ModeReview, Write: false, PRs: []model.PRRef{{Owner: "a", Repo: "b", Number: 1}}}
	if why := Authorize(ro, &model.Snapshot{}, "me", post); !strings.Contains(why, "read-only") {
		t.Fatalf("read-only critic authorized: %q", why)
	}
}

// Poll of a critic with no trusted authority is refused before any plugin call (review f0f3a1d9 M2).
func TestPollRefusesNoAuthority(t *testing.T) {
	w := &model.Critic{Name: "x", FormID: "@f", NoAuthority: true}
	if err := refuseNoAuthority(w); err == nil || !strings.Contains(err.Error(), "no trusted authority for @f") {
		t.Fatalf("%v", err)
	}
	if err := refuseNoAuthority(&model.Critic{Name: "y"}); err != nil {
		t.Fatalf("control: %v", err)
	}
}

type requestCaller struct{ got *plugin.Request }

func (c requestCaller) Call(_ context.Context, _ string, req plugin.Request) (*plugin.Reply, error) {
	*c.got = req
	return &plugin.Reply{}, nil
}

// A plugin is told the one host the credential may go to, or how to configure it. RED if call() stops sending either:
// every GitHub round would then fail with no way to see why.
func TestCallSendsTheCredHost(t *testing.T) {
	old, help := forge.CredHost(), forge.CredHostHelp()
	t.Cleanup(func() { forge.SetCredHost(old, help) })
	for _, c := range []struct{ host, help string }{{"example.ghe.com", ""}, {"", "how to configure one"}} {
		forge.SetCredHost(c.host, c.help)
		var got plugin.Request
		p := &Poller{Plugins: requestCaller{&got}}
		if _, err := p.call(context.Background(), &model.Critic{Name: "c", Source: "github-pr"}, plugin.Request{Op: plugin.OpRound}); err != nil {
			t.Fatal(err)
		}
		if got.CredHost != c.host || got.CredHostHelp != c.help {
			t.Errorf("sent %q, %q, want %q, %q", got.CredHost, got.CredHostHelp, c.host, c.help)
		}
	}
}

// Without an operator configured a Teams critic whose rules name him reads nothing: with the owner unknown, his own
// messages would wake the seat. Every other critic, a keel one above all, runs as before. RED if the round reaches
// the plugin, or if a critic that reads no Teams starts to ask for the value.
func TestTeamsRoundNeedsTheOperator(t *testing.T) {
	old := trigger.Operator()
	t.Cleanup(func() { trigger.SetOperator(old, "") })
	const sender = "8:orgid:00000000-0000-0000-0000-0000000000c1"
	named := json.RawMessage(`[{"not_from":"operator","action":"wake"},{"default":true,"action":"record"}]`)
	unnamed := json.RawMessage(`[{"default":true,"action":"wake"}]`)
	for _, c := range []struct {
		name, source, operator string
		rules                  json.RawMessage
		want                   bool
	}{
		{"teams, default rules, not set", "teams-chat", "", nil, false},
		{"teams, own rules naming him, not set", model.SourceTeamsLive, "", named, false},
		{"teams, rules without him, not set", "teams-chat", "", unnamed, true},
		{"teams, set", "teams-chat", sender, nil, true},
		{"keel, not set", "keel-threads", "", nil, true},
		{"keel, rules naming him, not set", "keel-threads", "", named, true},
		{"github cache, not set", model.SourceGHCache, "", nil, true},
	} {
		trigger.SetOperator(c.operator, "how to configure one")
		var got plugin.Request
		p := &Poller{Plugins: requestCaller{&got}}
		_, err := p.call(context.Background(), &model.Critic{Name: "c", Source: c.source, Trigger: c.rules}, plugin.Request{Op: plugin.OpRound})
		if ran := got.Op != ""; ran != c.want || (err == nil) != c.want {
			t.Errorf("%s: plugin ran %v, err %v", c.name, ran, err)
		}
		if err != nil && (!errors.Is(err, trigger.ErrNoOperator) || !strings.Contains(err.Error(), "how to configure one")) {
			t.Errorf("%s: error %v", c.name, err)
		}
	}
}
