package poll

import (
	"testing"
	"time"

	"github.com/gluck/ebac/sdk/model"
)

// #71gg D1: the core keeps an archived child for the GitHub cache until its lease ends, then drops it (its form
// lapsed: nothing to unarchive). RED if a lapsed one stays offered, or one with lease left is dropped.
func TestPruneArchivedDropsOnlyTheLapsed(t *testing.T) {
	now := time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC)
	w := &model.Critic{Runtime: model.Runtime{ArchivedChildren: map[string]model.ArchivedChild{
		"aether-issue-1": {ID: "@a", Until: now.Add(time.Minute)},
		"aether-issue-2": {ID: "@b", Until: now},
		"aether-issue-3": {ID: "@c", Until: now.Add(-time.Hour)},
	}}}
	pruneArchived(w, now)
	if len(w.Runtime.ArchivedChildren) != 1 || w.Runtime.ArchivedChildren["aether-issue-1"].ID != "@a" {
		t.Fatalf("archived after prune %v, want only aether-issue-1 (@a)", w.Runtime.ArchivedChildren)
	}
	pruneArchived(w, now.Add(time.Minute))
	if w.Runtime.ArchivedChildren != nil {
		t.Fatalf("archived after every lease ended %v, want none", w.Runtime.ArchivedChildren)
	}
}
