package form

import (
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// #108: pruneClosed ages an ended PR by its updated_at. The tree and the head
// the form keeps must carry it, or a carried PR reads back with none and is
// never pruned past the archival grace (77 PRs, 50 ended, all updated_at "").
func TestTheFormKeepsAPRsUpdatedAt(t *testing.T) {
	snap := &model.Snapshot{PRs: map[model.PRKey]*model.PRState{
		"acme/w#1": {Key: "acme/w#1", Owner: "acme", Repo: "w", Number: 1, State: "MERGED",
			UpdatedAt: "2026-11-30T10:00:00Z"},
	}}
	for name, raw := range map[string][]byte{
		"tree": model.MustJSON(prsTree(snap)),
		"head": model.MustJSON(prsHeads(snap)),
	} {
		got, err := prsFromTree(raw)
		if err != nil {
			t.Fatal(err)
		}
		if p := got["acme/w#1"]; p == nil || p.UpdatedAt != "2026-11-30T10:00:00Z" {
			t.Fatalf("%s: updated_at lost on the way through the form: %+v", name, p)
		}
	}
}
