package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Review r1 N3: the forms that may not leave exceed the cap (config.max lowered under 5 held PRs of ours): none is
// cut, and the round says so (log + register alarm cap-over), never silent.
func TestD2FixedFormsOverTheCapAlarm(t *testing.T) {
	now := d2Now
	st := State{Entities: map[string]*Entity{}}
	kids := map[string]string{}
	owned := map[string]map[string]json.RawMessage{}
	for _, n := range seq(1, 5) {
		k := ChildKey(capRepo, n)
		st.Entities[k] = &Entity{Repo: capRepo, N: n, State: "OPEN", Mine: true, Digest: "d", Mark: Mark{UpdatedAt: "2026-12-01T00:00:00Z", State: "OPEN"}}
		kids[k] = fmt.Sprintf("@%08d", n)
		owned[k] = map[string]json.RawMessage{}
	}
	c, _ := cfg(t, `{"repos":["`+capRepo+`"],"max":3,"rules":[{"repo":"`+capRepo+`","author":["ours"]}]}`)
	p := Pass{Reviewers: testRV, Config: c, Children: kids, Owned: owned}
	var log []string
	res := admitAtCap(p, &st, st.Entities, map[string]Mark{}, map[string]int{}, map[string]bool{}, map[string]bool{}, map[string]bool{},
		map[string]*Entity{}, false, now, func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) })
	if len(st.Entities) != 5 || res.over != 2 {
		t.Fatalf("%d entities left, over %d: want 5 kept and over 2", len(st.Entities), res.over)
	}
	if !strings.Contains(strings.Join(log, "\n"), "cap 3 forms: 5 forms may not leave (2 over)") {
		t.Fatalf("log %v: want the overflow named", log)
	}
}
