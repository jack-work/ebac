package poll

import (
	"sort"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// maxArchived bounds runtime.archived_children: past it the entries ending
// first are dropped (their forms lapse with their lease, as before).
const maxArchived = 200

// reuseArchived says a write for a key with no live child should bring its
// retired form back instead of minting a new one (evict =
// retire in place, re-admit = un-retire). A retire never un-retires, and the
// plugin's own Unarchive keeps its own path.
func reuseArchived(w *model.Critic, fw plugin.FormWrite) bool {
	if fw.Unarchive || fw.Retire || w.Runtime.Children[fw.Key] != "" {
		return false
	}
	_, ok := w.Runtime.ArchivedChildren[fw.Key]
	return ok
}

// noteRetired records every retired child among the archived ones, kept or
// not: a kept one was renewed now, so its lease ends at now+ChildLease; a not
// kept one ends no later. pruneArchived drops it once lapsed, and an
// unarchive of a lapsed form mints afresh (unarchiveChild).
func noteRetired(w *model.Critic, key, id string, keep bool, now time.Time) {
	if w.Runtime.ArchivedChildren == nil {
		w.Runtime.ArchivedChildren = map[string]model.ArchivedChild{}
	}
	w.Runtime.ArchivedChildren[key] = model.ArchivedChild{ID: id, Until: now.Add(model.ChildLease), Kept: keep}
	boundArchived(w)
}

// boundArchived drops archived entries while more than maxArchived are
// recorded: the not-kept (evicted) ones first, then the kept, each ending
// first (a kept idle issue of ours carries praxis state an eviction does not).
func boundArchived(w *model.Critic) {
	n := len(w.Runtime.ArchivedChildren) - maxArchived
	if n <= 0 {
		return
	}
	keys := make([]string, 0, len(w.Runtime.ArchivedChildren))
	for k := range w.Runtime.ArchivedChildren {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := w.Runtime.ArchivedChildren[keys[i]], w.Runtime.ArchivedChildren[keys[j]]
		if a.Kept != b.Kept {
			return !a.Kept
		}
		if !a.Until.Equal(b.Until) {
			return a.Until.Before(b.Until)
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys[:n] {
		delete(w.Runtime.ArchivedChildren, k)
	}
}
