package ghcache

import (
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// #93r B3 (12-02: the live cache sat at max 90 with 57 open issues of ours + 33 PRs while 6 open PRs of ours went
// untracked): config.max may be the core's MaxChildren (100), and 96 entities are all admitted under it. RED at
// MaxMax 90: max 100 is refused.
func TestMaxMayBeTheCoresMaxChildren(t *testing.T) {
	if MaxMax != model.MaxChildren {
		t.Fatalf("MaxMax %d, want the core's MaxChildren %d", MaxMax, model.MaxChildren)
	}
	if _, _, err := ParseConfig([]byte(`{"repos":["a/b"],"rules":[{"author":["a"]}],"max":100}`)); err != nil {
		t.Fatalf("max 100 refused: %v", err)
	}
}

// 96 tracked PRs under max 100: every one admitted, none logged "not tracked"; the state of 96 busy entities may
// pass MaxState: that is an over-bound.state alarm on the cut entities, never a failed round.
func TestNinetySixEntitiesAreAllAdmittedUnderMax100(t *testing.T) {
	w, _ := busyWorld(t, 96, 30, 30)
	var nums []string
	for i := 0; i < 96; i++ {
		nums = append(nums, itoa(3000+i))
	}
	w.c, w.ttl = cfg(t, `{"repos":["acme/widget"],"max":100,"rules":[{"repo":"acme/widget","prs":[`+strings.Join(nums, ",")+`]}]}`)
	r := w.round()
	r = w.round()
	if len(w.gh.children) != 96 || len(w.gh.children) > model.MaxChildren {
		t.Fatalf("%d children tracked, want all 96 (core max %d)", len(w.gh.children), model.MaxChildren)
	}
	if strings.Contains(strings.Join(r.Log, "\n"), "not tracked") {
		t.Fatalf("a PR was refused at the cap: %s", strings.Join(r.Log, "\n"))
	}
	alarmed := 0
	for _, e := range w.st.Entities {
		if _, ok := e.Alarms["over-bound.state"]; ok {
			alarmed++
		}
	}
	t.Logf("state of 96 busy entities: %d B (MaxState %d), %d alarmed over-bound.state", stateBytes(w), MaxState, alarmed)
	if alarmed == 0 && len(mustJSON(w.st)) > MaxState {
		t.Fatalf("state %d B past MaxState %d with no over-bound.state alarm", len(mustJSON(w.st)), MaxState)
	}
}

func itoa(n int) string {
	b := []byte{}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// Review N1 (zero margin at max 100): the live shape, 57 open issues of ours + 33 held PRs + 6 new open PRs + 2
// waiting creates, at max 100: every PR and both creates admitted, and the core accepts the round's reply
// (poll.ValidateForms, children counted after retires). The overflow shape (12 new PRs, 3 creates: 105 wanted)
// self-trims to max and the core still accepts the reply: never a refused round.
func TestAtMax100TheLiveShapeIsAdmittedAndTheCoreAcceptsTheReply(t *testing.T) {
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	w := newCapWorld(t, capCase{live: seq(1, 33), fresh: seq(200, 6), ours: seq(500, 57), creates: 2, max: 100, ttl: 24 * time.Hour}, now)
	r := w.run(t, now, false) // run fails the test if the core refuses the reply or the kids pass max
	for _, n := range seq(200, 6) {
		if _, ok := w.kids[ChildKey(capRepo, n)]; !ok {
			t.Fatalf("new PR %d not admitted at max 100: log %v", n, r.Log)
		}
	}
	if len(w.cg.mutations) != 2 || len(w.kids) != 98 {
		t.Fatalf("creates posted %d (want 2), forms %d (want 98)", len(w.cg.mutations), len(w.kids))
	}
	over := newCapWorld(t, capCase{live: seq(1, 33), fresh: seq(200, 12), ours: seq(500, 57), creates: 3, max: 100, ttl: 24 * time.Hour}, now)
	r = over.run(t, now, false)
	// #71gg D2: the idle issues of ours (tier 6) yield to the new PRs (tier 5): every new PR is tracked, issues are
	// archived to make room, and the set is exactly max.
	if len(over.kids) != 100 || !strings.Contains(strings.Join(r.Log, "\n"), "archived at the cap (tier 6") {
		t.Fatalf("overflow: forms %d (want exactly 100), log %v", len(over.kids), r.Log)
	}
	for _, n := range seq(200, 12) {
		if _, ok := over.kids[ChildKey(capRepo, n)]; !ok {
			t.Fatalf("overflow: new PR %d not admitted (an idle issue of ours should yield): log %v", n, r.Log)
		}
	}
}
