package ghcache

import (
	"strings"
	"testing"

	"github.com/gluck/ebac/sdk/model"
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
