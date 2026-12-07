package poll

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// An evicted child (retired, not kept) is still recorded among the archived children, so a
// re-admission brings the SAME form back instead of minting a copy. RED if a not-kept retire is forgotten, or a
// write for an archived key with no live child would mint.
func TestEvictedChildIsReusedOnReadmission(t *testing.T) {
	now := time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC)
	w := &model.Critic{Name: "gh-cache", Runtime: model.Runtime{Children: map[string]string{}}}

	noteRetired(w, "repo-pr-7", "@aa", false, now) // an eviction: no Keep
	a, ok := w.Runtime.ArchivedChildren["repo-pr-7"]
	if !ok || a.ID != "@aa" || !a.Until.Equal(now.Add(model.ChildLease)) {
		t.Fatalf("an evicted child was not recorded: %+v", w.Runtime.ArchivedChildren)
	}
	readmit := plugin.FormWrite{Key: "repo-pr-7", Set: map[string]json.RawMessage{}}
	if !reuseArchived(w, readmit) {
		t.Fatal("a re-admission would mint a second form instead of un-retiring @aa")
	}
	// Controls: a live child is written in place; an unknown key mints; a retire never un-retires; the plugin's
	// own Unarchive keeps its own path.
	w.Runtime.Children["repo-pr-1"] = "@live"
	w.Runtime.ArchivedChildren["repo-pr-1"] = model.ArchivedChild{ID: "@old", Until: now}
	for _, c := range []struct {
		name string
		fw   plugin.FormWrite
	}{
		{"live child", plugin.FormWrite{Key: "repo-pr-1"}},
		{"unknown key", plugin.FormWrite{Key: "repo-pr-9"}},
		{"a retire", plugin.FormWrite{Key: "repo-pr-7", Retire: true}},
		{"the plugin's Unarchive", plugin.FormWrite{Key: "repo-pr-7", Unarchive: true}},
	} {
		if reuseArchived(w, c.fw) {
			t.Errorf("%s: reuseArchived true", c.name)
		}
	}
}

// The archived map stays bounded at maxArchived, dropping the not-kept (evicted) entries first, each ending first;
// a kept idle issue of ours is never pushed out by evictions. RED if the map grows without bound (the critic form's
// state budget) or the bound drops a kept entry while not-kept ones remain.
func TestArchivedChildrenAreBounded(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	w := &model.Critic{Name: "gh-cache"}
	for i := 0; i < maxArchived+25; i++ {
		noteRetired(w, fmt.Sprintf("repo-pr-%d", i), fmt.Sprintf("@%d", i), i%2 == 0, now.Add(time.Duration(i)*time.Minute))
	}
	if n := len(w.Runtime.ArchivedChildren); n != maxArchived {
		t.Fatalf("%d archived kept, want %d", n, maxArchived)
	}
	for i := 0; i < maxArchived+25; i++ {
		_, ok := w.Runtime.ArchivedChildren[fmt.Sprintf("repo-pr-%d", i)]
		kept, oldOdd := i%2 == 0, i%2 == 1 && i < 50 // the 25 oldest not-kept go
		switch {
		case kept && !ok:
			t.Fatalf("kept repo-pr-%d was dropped while evicted entries remained", i)
		case oldOdd && ok:
			t.Fatalf("evicted repo-pr-%d (among the oldest) was kept past the bound", i)
		case !kept && !oldOdd && !ok:
			t.Fatalf("evicted repo-pr-%d (recent) was dropped", i)
		}
	}
}
