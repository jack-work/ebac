//go:build findings

package form

import (
	"encoding/json"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func TestFindingMergeCriticCanWriteANamelessCritic(t *testing.T) {
	base := json.RawMessage(`{"name":"keel-x"}`)
	out, _, err := mergeCritic(base, json.RawMessage(`{}`), base)
	if err == nil {
		if _, cerr := model.CheckCriticKey(out); cerr != nil {
			t.Fatalf("merge wrote %s: %v", out, cerr)
		}
	}
}

func TestFindingGuardRewritesHTMLCharsAndCountsThemRefused(t *testing.T) {
	cur := map[string]json.RawMessage{"inbox": json.RawMessage(`{"m":{"url":"http://x/?a=1&b=2"}}`)}
	set := map[string]json.RawMessage{"inbox": json.RawMessage(`{"m":{"url":"CHANGED"}}`)}
	guardItems(cur, set)
	again := map[string]json.RawMessage{"inbox": json.RawMessage(`{"m":{"url":"http://x/?a=1&b=2"}}`)}
	if n, _ := guardItems(cur, again); n != 0 {
		t.Fatalf("an unchanged item was counted refused")
	}
	if n, _ := guardItems(map[string]json.RawMessage{"inbox": set["inbox"]}, map[string]json.RawMessage{"inbox": json.RawMessage(`{"m":{"url":"http://x/?a=1&b=2"}}`)}); n != 0 {
		t.Fatalf("guard output, replayed as the form's value, differs byte-wise from the original: %s", set["inbox"])
	}
}
