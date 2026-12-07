package poll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func goalBeatCritic() *model.Critic {
	return &model.Critic{Name: "goal-beat-seat", Source: model.SourceGoalBeat, Maintainer: "@000000a1", Cache: "gh-cache", InputsForm: "@000000a1"}
}

// #137: a goal beat pings only the role in its trusted config (maintainer):
// a ping anywhere else, or with no maintainer, refuses the whole reply.
func TestAGoalBeatPingsOnlyItsTrustedMaintainer(t *testing.T) {
	w := goalBeatCritic()
	if err := ValidatePings(w, &plugin.Reply{Pings: []plugin.Ping{{To: "@000000a1", Text: "goal beat: #1 head a -> b"}}}); err != nil {
		t.Fatalf("a ping to the maintainer refused: %v", err)
	}
	for name, c := range map[string]struct {
		w  *model.Critic
		to string
	}{
		"another role":  {w, "@000000a2"},
		"no maintainer": {&model.Critic{Name: "g", Source: model.SourceGoalBeat}, "@000000a1"},
	} {
		err := ValidatePings(c.w, &plugin.Reply{Pings: []plugin.Ping{{To: c.to, Text: "goal beat: #1 head a -> b"}}})
		if err == nil || err.Error() != "ping 0: a goal beat pings only its trusted maintainer: reply refused" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A goal beat writes no form and no form key: a reply that tries is refused.
func TestAGoalBeatWritesNoForm(t *testing.T) {
	w := goalBeatCritic()
	err := ValidateForms(w, &plugin.Reply{Forms: []plugin.FormWrite{{Inputs: true, Set: map[string]json.RawMessage{"beat": json.RawMessage(`{}`)}}}})
	if err == nil || err.Error() != "source goal-beat may not write other forms (1 form writes): reply refused" {
		t.Fatalf("a form write: %v", err)
	}
	err = SourceKeysOnly(model.SourceGoalBeat, &plugin.Reply{Set: map[string]json.RawMessage{"beat": json.RawMessage(`{}`)}})
	if err == nil || err.Error() != `plugin gh may not set form key "beat" (goal-beat keys: none): reply refused` {
		t.Fatalf("a key write: %v", err)
	}
}

// A validated goal-beat round's ping reaches the seat's role (landForms sends
// it though the source writes no form), and the delivery settles the state:
// delivered drops what the ping carried (F3).
func TestAGoalBeatRoundSendsItsPing(t *testing.T) {
	var sent []string
	var out strings.Builder
	p := &Poller{Out: &out,
		Send:   func(_ context.Context, to, msg string) error { sent = append(sent, to+" "+msg); return nil },
		Holder: func(context.Context, string) bool { return true }}
	w := goalBeatCritic()
	w.Runtime.GoalBeat = &model.GoalBeatState{Pending: []model.GoalDelta{{PR: 101, Text: "#101 head 1111111 -> 2222222"}, {PR: 202, Text: "#202 state OPEN -> MERGED"}}, InFlight: 1, PingedAt: time.Unix(1794000000, 0)}
	err := p.landForms(context.Background(), w, &plugin.Reply{Pings: []plugin.Ping{{To: "@000000a1", Text: "goal beat: #101 head 1111111 -> 2222222; +1 more"}}})
	if err != nil || !reflect.DeepEqual(sent, []string{"@000000a1 goal beat: #101 head 1111111 -> 2222222; +1 more"}) {
		t.Fatalf("err %v sent %q out %q", err, sent, out.String())
	}
	if st := w.Runtime.GoalBeat; !reflect.DeepEqual(st.Pending, []model.GoalDelta{{PR: 202, Text: "#202 state OPEN -> MERGED"}}) || st.InFlight != 0 || st.PingedAt.IsZero() {
		t.Fatalf("after delivery: %+v", st)
	}
}

// F3: a ping that does not reach the seat (no holder, a failed send) keeps
// every delta, clears pinged_at and asks a round after the coalesce window;
// B4: a dry run sends nothing and settles nothing.
func TestAnUndeliveredOrDryRunGoalBeatPingKeepsItsDeltas(t *testing.T) {
	for name, c := range map[string]struct {
		dry    bool
		holder bool
		fail   bool
	}{"no holder": {holder: false}, "a failed send": {holder: true, fail: true}, "a dry run": {dry: true, holder: true}} {
		var sent []string
		var rewoke []string
		var out strings.Builder
		pinged := time.Unix(1794000000, 0)
		p := &Poller{Out: &out, DryRun: c.dry,
			Send: func(_ context.Context, to, msg string) error {
				if c.fail {
					return errors.New("send refused")
				}
				sent = append(sent, to+" "+msg)
				return nil
			},
			Holder: func(context.Context, string) bool { return c.holder },
			Rewake: func(critic, key string, at time.Time) { rewoke = append(rewoke, critic+" "+key) }}
		w := goalBeatCritic()
		w.Runtime.GoalBeat = &model.GoalBeatState{Pending: []model.GoalDelta{{PR: 101, Text: "#101 head 1111111 -> 2222222"}}, InFlight: 1, PingedAt: pinged}
		if err := p.landForms(context.Background(), w, &plugin.Reply{Pings: []plugin.Ping{{To: "@000000a1", Text: "goal beat: #101 head 1111111 -> 2222222"}}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		st := w.Runtime.GoalBeat
		if len(sent) != 0 || len(st.Pending) != 1 {
			t.Errorf("%s: sent %q pending %+v", name, sent, st.Pending)
		}
		if c.dry {
			if st.InFlight != 1 || !st.PingedAt.Equal(pinged) || len(rewoke) != 0 || !strings.Contains(out.String(), "DRY RUN: would ping @000000a1") {
				t.Errorf("%s: settled %+v rewoke %q out %q", name, st, rewoke, out.String())
			}
			continue
		}
		if st.InFlight != 0 || !st.PingedAt.IsZero() || !reflect.DeepEqual(rewoke, []string{"goal-beat-seat goal-beat"}) {
			t.Errorf("%s: %+v rewoke %q", name, st, rewoke)
		}
	}
}

// N5: of the seat's role form, a goal beat is handed only beat.goal_prs.
func TestAGoalBeatIsHandedOnlyItsGoalList(t *testing.T) {
	keys := map[string]json.RawMessage{
		"beat":      json.RawMessage(`{"goal_prs":"101 202","charge":"a long charge text","notes":["x"]}`),
		"reminders": json.RawMessage(`{"role":["y"]}`),
		"mantra":    json.RawMessage(`"z"`),
	}
	got := goalBeatInputs(keys)
	if want := `{"beat":{"goal_prs":"101 202"}}`; string(model.MustJSON(got)) != want {
		t.Fatalf("handed %s, want %s", model.MustJSON(got), want)
	}
	for name, k := range map[string]map[string]json.RawMessage{
		"no beat": {"mantra": json.RawMessage(`"z"`)}, "no list": {"beat": json.RawMessage(`{"charge":"c"}`)}, "beat not an object": {"beat": json.RawMessage(`"101"`)},
	} {
		if got := goalBeatInputs(k); len(got) != 0 {
			t.Errorf("%s: handed %s", name, model.MustJSON(got))
		}
	}
}

// The core hands a goal beat the gh of each LISTED PR's cache form only:
// never an unlisted child (not even read), nothing for a PR the cache does
// not hold, a form gone or without gh; a daemon not answering fails the
// round instead of reading as "no change".
func TestAGoalBeatReadsOnlyItsListedPRsCacheForms(t *testing.T) {
	children := map[string]string{"widget-pr-101": "@c101", "widget-pr-202": "@c202", "widget-pr-303": "@c303", "widget-pr-404": "@c404", "widget-pr-999": "@c999"}
	forms := map[string]map[string]json.RawMessage{
		"@c101": {"gh": json.RawMessage(`{"number":101,"head":"a"}`), "sync": json.RawMessage(`{}`)},
		"@c303": {"sync": json.RawMessage(`{}`)}, // no gh yet
		"@c999": {"gh": json.RawMessage(`{"number":999,"head":"z"}`)},
	}
	var reads []string
	read := func(id string) (map[string]json.RawMessage, error) {
		reads = append(reads, id)
		if id == "@c202" {
			return nil, errors.New("form @c202: not found") // retired between the listing and the read
		}
		if id == "@c404" {
			return forms["@c404"], nil
		}
		return forms[id], nil
	}
	owned, err := goalBeatOwned([]int{101, 202, 303, 404, 555}, "acme/widget", children, read)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]json.RawMessage{"widget-pr-101": {"gh": json.RawMessage(`{"number":101,"head":"a"}`)}}
	if !reflect.DeepEqual(owned, want) {
		t.Fatalf("owned %v, want %v", owned, want)
	}
	if got := strings.Join(reads, " "); got != "@c101 @c202 @c303 @c404" {
		t.Fatalf("read %q: an unlisted child (@c999) or a PR the cache lacks was read", got)
	}
	down := func(string) (map[string]json.RawMessage, error) {
		return nil, fmt.Errorf("dial angelus at /run/x: connection refused")
	}
	if _, err := goalBeatOwned([]int{101}, "acme/widget", children, down); err == nil || err.Error() != "dial angelus at /run/x: connection refused" {
		t.Fatalf("daemon down: %v (want the round failed)", err)
	}
}
