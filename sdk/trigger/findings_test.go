//go:build findings

package trigger

import (
	"encoding/json"
	"testing"

	"github.com/gluck/ebac/sdk/model"
)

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
