//go:build findings

package trigger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gluck/ebac/sdk/model"
)

func TestFindingGlobManyDoubleStarsIsNotExponential(t *testing.T) {
	g := strings.Repeat("**/a/", 12) + "z"
	p := strings.TrimSuffix(strings.Repeat("a/", 40), "/")
	done := make(chan bool, 1)
	go func() { done <- Glob(g, p) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Glob with 12 '**' segments over a 40 segment path did not finish in 5s")
	}
}

func FuzzFindingGlobCost(f *testing.F) {
	f.Add(6, 30, "a", "z")
	f.Fuzz(func(t *testing.T, stars, depth int, lit, tail string) {
		if stars < 0 || stars > 10 || depth < 0 || depth > 30 || strings.ContainsAny(lit+tail, "/*?[\\") {
			t.Skip()
		}
		g := strings.Repeat("**/"+lit+"/", stars) + tail
		p := strings.Repeat(lit+"/", depth) + "end"
		start := time.Now()
		Glob(g, p)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("Glob(%d stars, depth %d) took %s", stars, depth, d)
		}
	})
}

func TestFindingBlankNotFromMatchesEveryEvent(t *testing.T) {
	for _, raw := range []string{
		`[{"not_from":"","action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"not_from":null,"action":"drop"},{"default":true,"action":"wake"}]`,
		`[{"not_from":[""],"action":"drop"},{"default":true,"action":"wake"}]`,
	} {
		rs, err := Parse(json.RawMessage(raw))
		if err != nil {
			continue
		}
		kept, dropped := rs.Apply([]model.Event{{Kind: "teams_new", Author: "alice", Text: "x"}}, nil)
		if len(dropped) == 1 && len(kept) == 0 {
			t.Errorf("%s: a rule with a blank not_from dropped every event", raw)
		}
	}
}
