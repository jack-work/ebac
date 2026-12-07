package goalbeat

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// t0 is the rows' clock.
var t0 = time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)

const (
	seat = "@000000a1"
	repo = "acme/widget"
)

// pr is one cache entity's gh as the GitHub cache writes it (fixture shape:
// the fields a goal beat reads plus ones it must ignore).
type pr struct {
	n                                  int
	head, state, mergeable, mergeState string
	draft                              bool
	decision                           string
	reviews                            map[string][2]string // login -> {state, sha}
	updated                            string               // a field a goal beat ignores
}

func (p pr) gh() json.RawMessage {
	rv := map[string]map[string]string{}
	for login, r := range p.reviews {
		rv[login] = map[string]string{"state": r[0], "sha": r[1], "at": "2026-12-03T21:00:00Z"}
	}
	return model.MustJSON(map[string]any{"kind": "pr", "number": p.n, "url": fmt.Sprintf("https://ghe.example.com/acme/widget/pull/%d", p.n),
		"state": p.state, "draft": p.draft, "head": p.head, "mergeable": p.mergeable, "merge_state": p.mergeState,
		"review_decision": p.decision, "reviews": rv, "updated_at": p.updated, "rollup": "SUCCESS", "checks": map[string]any{}})
}

const (
	h1 = "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	h2 = "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	h3 = "1111111ccccccccccccccccccccccccccccccccc" // shares h1's 7-character prefix
)

func open(n int, head string) pr {
	return pr{n: n, head: head, state: "OPEN", mergeable: "MERGEABLE", mergeState: "CLEAN", decision: "REVIEW_REQUIRED"}
}

func with(p pr, f func(*pr)) pr { f(&p); return p }

// seen is the state a prior round left for p.
func seen(p pr) model.GoalFields {
	f, ok := fieldsOf(map[string]json.RawMessage{"gh": p.gh()}, p.n)
	if !ok {
		panic("fixture unreadable")
	}
	return f
}

func deltas(texts ...string) []model.GoalDelta {
	var out []model.GoalDelta
	for _, t := range texts {
		n, _ := strconv.Atoi(strings.TrimPrefix(strings.Fields(t)[0], "#"))
		out = append(out, model.GoalDelta{PR: n, Text: t})
	}
	return out
}

type row struct {
	name    string
	list    string // beat.goal_prs; "-" = no beat key
	prior   map[int]pr
	missing []int // PRs the prior round found off the cache
	pending []string
	pinged  time.Time // zero: never pinged
	cache   []pr      // the cache forms the core hands this round
	extra   []pr      // forms of unlisted PRs (the core never hands them): must change nothing
	// want
	ping      string   // "" = no ping
	pend      []string // Pending after the round (a ping keeps what it carried until delivery)
	inFlight  int
	rewake    string // "" = none
	seenAfter []int  // PR numbers in Seen after the round
	pingedAt  time.Time
}

const headMove = "#101 head 1111111 -> 2222222"

func rows() []row {
	moved := open(101, h2)
	return []row{
		{name: "a head move on a listed PR pings once, naming it", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{moved}, ping: "goal beat: " + headMove, pend: []string{headMove}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "no field change pings nothing", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.updated = "2026-12-03T21:59:00Z" })}, seenAfter: []int{101}},
		{name: "an unlisted PR moving pings nothing", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{open(101, h1)}, extra: []pr{open(202, h2)}, seenAfter: []int{101}},
		{name: "first sight of a listed PR is a baseline, never a ping", list: "101 303", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{open(101, h1), open(303, h2)}, seenAfter: []int{101, 303}},
		{name: "state flip pings", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.state = "MERGED" })}, ping: "goal beat: #101 state OPEN -> MERGED",
			pend: []string{"#101 state OPEN -> MERGED"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "draft flip pings", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.draft = true })}, ping: "goal beat: #101 draft false -> true",
			pend: []string{"#101 draft false -> true"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "mergeable flip pings", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.mergeable = "CONFLICTING" })}, ping: "goal beat: #101 mergeable MERGEABLE -> CONFLICTING",
			pend: []string{"#101 mergeable MERGEABLE -> CONFLICTING"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "merge state flip pings", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.mergeState = "BEHIND" })}, ping: "goal beat: #101 merge_state CLEAN -> BEHIND",
			pend: []string{"#101 merge_state CLEAN -> BEHIND"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "UNKNOWN or empty mergeability is no value: no ping, the last known kept", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.mergeable, p.mergeState = "UNKNOWN", "" })}, seenAfter: []int{101}},
		{name: "review decision flip pings", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) { p.decision = "APPROVED" })}, ping: "goal beat: #101 review_decision REVIEW_REQUIRED -> APPROVED",
			pend: []string{"#101 review_decision REVIEW_REQUIRED -> APPROVED"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "a review at head pings; one on an older head does not", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{with(open(101, h1), func(p *pr) {
				p.reviews = map[string][2]string{"bob": {"APPROVED", h1}, "carol": {"COMMENTED", "0000000ffff"}}
			})}, ping: "goal beat: #101 reviews_at_head none -> bob=APPROVED",
			pend: []string{"#101 reviews_at_head none -> bob=APPROVED"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "two heads sharing a 7-character prefix are a move, rendered apart", list: "101", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{open(101, h3)}, ping: "goal beat: #101 head 1111111a -> 1111111c",
			pend: []string{"#101 head 1111111a -> 1111111c"}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "a move inside 5 min of the last ping is held, with a wake at the window's end", list: "101", prior: map[int]pr{101: open(101, h1)},
			pinged: t0.Add(-2 * time.Minute), cache: []pr{moved},
			pend: []string{headMove}, rewake: t0.Add(3 * time.Minute).Format(time.RFC3339Nano), seenAfter: []int{101}, pingedAt: t0.Add(-2 * time.Minute)},
		{name: "a flap held in the window is ONE ping when it ends", list: "101", prior: map[int]pr{101: open(101, h1)},
			pinged: t0.Add(-5 * time.Minute), pending: []string{"#101 state OPEN -> CLOSED", "#101 state CLOSED -> OPEN"}, cache: []pr{open(101, h1)},
			ping: "goal beat: #101 state OPEN -> CLOSED; #101 state CLOSED -> OPEN", pend: []string{"#101 state OPEN -> CLOSED", "#101 state CLOSED -> OPEN"},
			inFlight: 2, seenAfter: []int{101}, pingedAt: t0},
		{name: "a move after the window pings at once", list: "101", prior: map[int]pr{101: open(101, h1)},
			pinged: t0.Add(-6 * time.Minute), cache: []pr{moved}, ping: "goal beat: " + headMove, pend: []string{headMove}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "a PR taken off the list is forgotten: its move and its held delta ping nothing", list: "101", prior: map[int]pr{101: open(101, h1), 202: open(202, h1)},
			pending: []string{"#202 state OPEN -> CLOSED"}, cache: []pr{open(101, h1)}, extra: []pr{open(202, h2)}, seenAfter: []int{101}},
		{name: "a listed PR going off the cache is told once and keeps what was seen", list: "101 202", prior: map[int]pr{101: open(101, h1), 202: open(202, h1)},
			cache: []pr{open(101, h1)}, ping: "goal beat: #202 not on the GitHub cache: unwatched", pend: []string{"#202 not on the GitHub cache: unwatched"},
			inFlight: 1, seenAfter: []int{101, 202}, pingedAt: t0},
		{name: "a PR still off the cache is not told again", list: "101 202", prior: map[int]pr{101: open(101, h1), 202: open(202, h1)}, missing: []int{202},
			cache: []pr{open(101, h1)}, seenAfter: []int{101, 202}},
		{name: "a bad token is skipped, the rest diffed", list: "abc, #101 101 -4", prior: map[int]pr{101: open(101, h1)},
			cache: []pr{moved}, ping: "goal beat: " + headMove, pend: []string{headMove}, inFlight: 1, seenAfter: []int{101}, pingedAt: t0},
		{name: "no beat key: nothing listed, nothing pinged, the seen list emptied", list: "-", prior: map[int]pr{101: open(101, h1)}},
	}
}

func critic(st *model.GoalBeatState) model.Critic {
	w := model.Critic{Name: "goal-beat-seat", Source: model.SourceGoalBeat, Maintainer: seat, Cache: "gh-cache", InputsForm: seat, DiscoverRepo: repo}
	w.Runtime.GoalBeat = st
	return w
}

func request(w model.Critic, list string, cache ...pr) plugin.Request {
	inputs := map[string]json.RawMessage{}
	if list != "-" {
		inputs[model.GoalBeatListKey] = model.MustJSON(map[string]string{model.GoalBeatListField: list})
	}
	owned := map[string]map[string]json.RawMessage{}
	for _, p := range cache {
		owned[model.GHCachePRKey(repo, p.n)] = map[string]json.RawMessage{"gh": p.gh()}
	}
	// GH names a binary that does not exist: a goal beat that touched the forge would fail the round.
	return plugin.Request{Op: plugin.OpRound, Critic: w, Inputs: inputs, Owned: owned, GH: "/nonexistent/gh-must-not-run"}
}

func run(t *testing.T, r row) (*plugin.Reply, *model.GoalBeatState) {
	t.Helper()
	st := &model.GoalBeatState{Seen: map[string]model.GoalFields{}, Pending: deltas(r.pending...), PingedAt: r.pinged}
	for n, p := range r.prior {
		st.Seen[fmt.Sprint(n)] = seen(p)
	}
	if len(r.missing) > 0 {
		st.Missing = map[string]bool{}
		for _, n := range r.missing {
			st.Missing[fmt.Sprint(n)] = true
		}
	}
	rep, err := Plugin{Now: func() time.Time { return t0 }}.Handle(context.Background(), request(critic(st), r.list, append(append([]pr{}, r.cache...), r.extra...)...))
	if err != nil {
		t.Fatalf("%s: %v", r.name, err)
	}
	return rep, rep.Critic.Runtime.GoalBeat
}

func texts(ds []model.GoalDelta) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Text)
	}
	return out
}

// #137: the goal beat's whole contract, one declarative row per arm. RED if
// a listed move does not ping exactly once, an unlisted or unchanged PR
// pings, a first sight or an UNKNOWN mergeability pings, a flap in the
// window pings more than once or is lost, or a ping names anything but the
// trusted maintainer.
func TestGoalBeatRows(t *testing.T) {
	for _, r := range rows() {
		rep, st := run(t, r)
		var got string
		switch len(rep.Pings) {
		case 0:
		case 1:
			if rep.Pings[0].To != seat {
				t.Errorf("%s: ping to %s, want %s", r.name, rep.Pings[0].To, seat)
			}
			got = rep.Pings[0].Text
		default:
			t.Errorf("%s: %d pings, want at most 1", r.name, len(rep.Pings))
		}
		if got != r.ping {
			t.Errorf("%s: ping %q, want %q", r.name, got, r.ping)
		}
		if p := texts(st.Pending); !reflect.DeepEqual(p, r.pend) {
			t.Errorf("%s: pending %q, want %q", r.name, p, r.pend)
		}
		if st.InFlight != r.inFlight {
			t.Errorf("%s: in flight %d, want %d", r.name, st.InFlight, r.inFlight)
		}
		var rw string
		if rep.Rewake != nil {
			rw = rep.Rewake["goal-beat"]
			if len(rep.Rewake) != 1 {
				t.Errorf("%s: rewake %v, want one", r.name, rep.Rewake)
			}
		}
		if rw != r.rewake {
			t.Errorf("%s: rewake %q, want %q", r.name, rw, r.rewake)
		}
		var ns []string
		for k := range st.Seen {
			ns = append(ns, k)
		}
		var want []string
		for _, n := range r.seenAfter {
			want = append(want, fmt.Sprint(n))
		}
		if strings.Join(sorted(ns), " ") != strings.Join(want, " ") {
			t.Errorf("%s: seen %v, want %v", r.name, sorted(ns), want)
		}
		if !st.PingedAt.Equal(r.pingedAt) {
			t.Errorf("%s: pinged_at %s, want %s", r.name, st.PingedAt, r.pingedAt)
		}
		if len(rep.Forms) != 0 || len(rep.Set) != 0 || len(rep.Unset) != 0 {
			t.Errorf("%s: wrote forms/keys %v %v %v: a goal beat writes none", r.name, rep.Forms, rep.Set, rep.Unset)
		}
		if rep.Spend != nil {
			t.Errorf("%s: spend %v: a goal beat makes no forge call", r.name, rep.Spend)
		}
	}
	// The UNKNOWN row keeps the last known mergeability: the next real value compares against it.
	for _, r := range rows() {
		if strings.HasPrefix(r.name, "UNKNOWN") {
			_, st := run(t, r)
			if f := st.Seen["101"]; f.Mergeable != "MERGEABLE" || f.MergeState != "CLEAN" {
				t.Errorf("UNKNOWN replaced the last known: %+v", f)
			}
		}
	}
}

// B1: the state survives a real round trip (the core's Adopt, a save and a
// reload as JSON): round 1 baselines, round 2 pings the move, the core
// settles the delivery, round 3 pings nothing. RED if the core drops the
// goal beat's state between rounds (every round a first sight, never a ping).
func TestAGoalBeatArmsAcrossRoundsThroughTheCore(t *testing.T) {
	core := critic(nil)
	round := func(at time.Time, cache pr) *plugin.Reply {
		t.Helper()
		rep, err := Plugin{Now: func() time.Time { return at }}.Handle(context.Background(), request(core, "101", cache))
		if err != nil {
			t.Fatal(err)
		}
		plugin.Adopt(&core, rep.Critic)
		var reloaded model.Critic // the store saves the critic as JSON and loads it back
		if err := json.Unmarshal(model.MustJSON(core), &reloaded); err != nil {
			t.Fatal(err)
		}
		core = reloaded
		return rep
	}
	if rep := round(t0, open(101, h1)); len(rep.Pings) != 0 {
		t.Fatalf("round 1 (baseline) pinged %+v", rep.Pings)
	}
	rep := round(t0.Add(time.Minute), open(101, h2))
	if len(rep.Pings) != 1 || rep.Pings[0].Text != "goal beat: "+headMove {
		t.Fatalf("round 2 pings %+v, want the head move", rep.Pings)
	}
	core.Runtime.GoalBeat.GoalBeatDelivered(true) // the core, after the send
	if rep := round(t0.Add(7*time.Minute), open(101, h2)); len(rep.Pings) != 0 {
		t.Fatalf("round 3 (no change) pinged %+v", rep.Pings)
	}
	if st := core.Runtime.GoalBeat; len(st.Pending) != 0 || st.InFlight != 0 {
		t.Fatalf("after delivery: pending %q in flight %d", texts(st.Pending), st.InFlight)
	}
}

// F3: a ping that did not reach the seat keeps its deltas and pings again
// at the next round; a delivered one drops exactly what it carried.
func TestAnUndeliveredPingIsKeptAndSentAgain(t *testing.T) {
	r := rows()[0]
	_, st := run(t, r)
	st.GoalBeatDelivered(false)
	if p := texts(st.Pending); !reflect.DeepEqual(p, []string{headMove}) || !st.PingedAt.IsZero() || st.InFlight != 0 {
		t.Fatalf("not delivered: pending %q pinged_at %s in flight %d", p, st.PingedAt, st.InFlight)
	}
	rep, err := Plugin{Now: func() time.Time { return t0.Add(time.Minute) }}.Handle(context.Background(), request(critic(st), "101", open(101, h2)))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pings) != 1 || rep.Pings[0].Text != "goal beat: "+headMove {
		t.Fatalf("the kept delta was not pinged again: %+v", rep.Pings)
	}
	got := rep.Critic.Runtime.GoalBeat
	got.Pending = append(got.Pending, model.GoalDelta{PR: 101, Text: "#101 state OPEN -> MERGED"}) // arrived after the ping
	got.GoalBeatDelivered(true)
	if p := texts(got.Pending); !reflect.DeepEqual(p, []string{"#101 state OPEN -> MERGED"}) {
		t.Fatalf("delivered: pending %q, want only the delta the ping did not carry", p)
	}
}

// B4: a dry run returns the state it was given (no baseline taken, no
// pending cleared, no pinged_at), though it says what it would ping.
func TestADryRunChangesNoState(t *testing.T) {
	r := rows()[0]
	st := &model.GoalBeatState{Seen: map[string]model.GoalFields{"101": seen(open(101, h1))}, Listed: []int{101}}
	before := string(model.MustJSON(st))
	req := request(critic(st), "101 303", open(101, h2), open(303, h1))
	req.DryRun = true
	rep, err := Plugin{Now: func() time.Time { return t0 }}.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if after := string(model.MustJSON(rep.Critic.Runtime.GoalBeat)); after != before {
		t.Fatalf("dry run changed the state:\n%s\n%s", before, after)
	}
	if len(rep.Pings) != 1 || rep.Pings[0].Text != r.ping {
		t.Fatalf("dry run would-ping %+v, want %q", rep.Pings, r.ping)
	}
}

// The round after a held move, at the window's end, sends the held delta:
// held, then one ping, never lost (the row pair the coalesce window lives on).
func TestAHeldMoveIsPingedWhenTheWindowEnds(t *testing.T) {
	var r row
	for _, x := range rows() {
		if strings.HasPrefix(x.name, "a move inside 5 min") {
			r = x
		}
	}
	_, st := run(t, r)
	end := t0.Add(3 * time.Minute)
	rep, err := Plugin{Now: func() time.Time { return end }}.Handle(context.Background(), request(critic(st), "101", open(101, h2)))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pings) != 1 || rep.Pings[0].Text != "goal beat: "+headMove {
		t.Fatalf("pings %+v, want the held delta once", rep.Pings)
	}
	if got := rep.Critic.Runtime.GoalBeat; got.InFlight != 1 || !got.PingedAt.Equal(end) {
		t.Fatalf("after the flush: in flight %d pinged_at %s", got.InFlight, got.PingedAt)
	}
}

// A goal beat with no trusted maintainer refuses the round: it has no one it may wake.
func TestNoMaintainerRefusesTheRound(t *testing.T) {
	w := model.Critic{Name: "goal-beat-x", Source: model.SourceGoalBeat, Cache: "gh-cache", InputsForm: seat}
	_, err := Plugin{Now: func() time.Time { return t0 }}.Handle(context.Background(), plugin.Request{Op: plugin.OpRound, Critic: w})
	if err == nil || err.Error() != "goal-beat-x: no maintainer (the seat's role it pings): set it in the trusted config" {
		t.Fatalf("err %v", err)
	}
}

// Many deltas stay one line inside the core's 400-byte bound: the oldest
// that fit are carried, the rest counted ("+K more") and left pending, with
// a wake at the window's end.
func TestManyDeltasCarryWhatFitsAndKeepTheRest(t *testing.T) {
	var ds []model.GoalDelta
	for i := 0; i < 30; i++ {
		ds = append(ds, model.GoalDelta{PR: 1000 + i, Text: fmt.Sprintf("#%d head 1111111 -> 2222222", 1000+i)})
	}
	got, carried := pingText(ds)
	want := "goal beat: #1000 head 1111111 -> 2222222; #1001 head 1111111 -> 2222222; #1002 head 1111111 -> 2222222; #1003 head 1111111 -> 2222222; #1004 head 1111111 -> 2222222; #1005 head 1111111 -> 2222222; #1006 head 1111111 -> 2222222; #1007 head 1111111 -> 2222222; #1008 head 1111111 -> 2222222; #1009 head 1111111 -> 2222222; #1010 head 1111111 -> 2222222; #1011 head 1111111 -> 2222222; +18 more"
	if got != want || carried != 12 {
		t.Fatalf("got %d carried, %q\nwant 12, %q", carried, got, want)
	}
	if len(got) > maxPingText {
		t.Fatalf("%d bytes > %d", len(got), maxPingText)
	}
}

// F4: one delta too long for the line is cut, never dropped to an empty ping.
func TestAnOversizedDeltaIsCutNotDropped(t *testing.T) {
	long := "#7 reviews_at_head none -> " + strings.Repeat("a", 500)
	got, carried := pingText([]model.GoalDelta{{PR: 7, Text: long}, {PR: 8, Text: "#8 state OPEN -> MERGED"}})
	want := "goal beat: " + long[:400-len("goal beat: ")-len("; +2 more")-len("...")] + "...; +1 more"
	if got != want || carried != 1 || len(got) > maxPingText {
		t.Fatalf("got %d bytes carried %d: %q\nwant %q", len(got), carried, got, want)
	}
}

func sorted(s []string) []string {
	out := append([]string{}, s...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// #137b: a successful round clears the failure the core recorded before the
// beat had its inputs form (live shape: goal-beat-the-lead, 12-05, ebac ls
// '9 consecutive failures', last success never, the error below verbatim but the seat name).
// RED if a healthy beat keeps reporting the old failure.
func TestASuccessfulRoundClearsTheRecordedFailure(t *testing.T) {
	for _, list := range []string{"101", "-"} { // a round with work and one with none both succeed
		st := &model.GoalBeatState{Seen: map[string]model.GoalFields{"101": seen(open(101, h1))}, Listed: []int{101}}
		w := critic(st)
		w.Runtime.ConsecutiveFailures = 9
		w.Runtime.LastError = "goal-beat-the-lead: no inputs form (the seat's role form with beat.goal_prs): set it in the trusted config"
		rep, err := Plugin{Now: func() time.Time { return t0 }}.Handle(context.Background(), request(w, list, open(101, h2)))
		if err != nil {
			t.Fatal(err)
		}
		rt := rep.Critic.Runtime
		if rt.ConsecutiveFailures != 0 || rt.LastError != "" || !rt.LastSuccess.Equal(t0) {
			t.Fatalf("list %q: after a successful round failures=%d error=%q last_success=%v, want 0, \"\", %v",
				list, rt.ConsecutiveFailures, rt.LastError, rt.LastSuccess, t0)
		}
	}
}

// #137b witness: a refused round (no maintainer) records nothing as a success.
func TestARefusedRoundIsNoSuccess(t *testing.T) {
	w := critic(nil)
	w.Maintainer = ""
	w.Runtime.ConsecutiveFailures = 2
	rep, err := Plugin{Now: func() time.Time { return t0 }}.Handle(context.Background(), plugin.Request{Op: plugin.OpRound, Critic: w})
	if err == nil || rep != nil {
		t.Fatalf("a round with no maintainer must fail: rep=%v err=%v", rep, err)
	}
}
