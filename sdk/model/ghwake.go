package model

import "strings"

// GHCacheWakePaths are the entity-form paths whose change by a seat asks
// for a write (augustine contract 5, A3 write-on-change): the cache's write
// fields and its creation slots. ebacd follows every entity form of a
// github-cache critic and, on a change touching one of these (or an
// ancestor of one, a whole subtree written at once), runs that entity's
// write within seconds instead of at the next cadence round. "*" is one
// path segment. The plugin's three-way base, not this list, decides whether
// anything is written: a change by ebac itself costs one local check.
var GHCacheWakePaths = []string{
	"gh.title", "gh.body", "gh.labels", "gh.draft",
	"gh.threads.*.resolved", "gh.threads.*.replies", "gh.threads.*.comments.*.body",
	"gh.comments.*.body",
	"want.comments.new.*",
	"ours.praxis_new.*", "ours.pr_new.*", "ours.prbody_import.*",
	// #71aa: an issue's praxis keys (praxis adopt, praxis edit) re-render its body.
	"praxis",
	// An enrolled PR's body slots and its enrollment (the PR body renderer).
	"body", "prbody.enrolled",
	// A seat's main-side red citation moves the PR's merge_ready (merge.go).
	"merge.main_red",
	// A create is recorded one round and POSTed the next (record before POST):
	// the record ebac writes (sync.comment_new on the entity, sync.praxis_new
	// on the register) wakes that next round, so a create lands in seconds too.
	"sync.comment_new.*", "sync.praxis_new.*", "sync.pr_new.*",
}

// GHCacheRegisterWake is the wake key of a github-cache critic's own role form
// (the register: ours.praxis_new issue asks), beside its entity keys.
const GHCacheRegisterWake = "@register"

// GHCacheWakes reports whether a change at path (dot-separated) can touch a
// write field: path is one of GHCacheWakePaths, lies under one, or is an
// ancestor of one.
func GHCacheWakes(path string) bool {
	if path == "" {
		return false
	}
	got := strings.Split(path, ".")
	for _, pat := range GHCacheWakePaths {
		want := strings.Split(pat, ".")
		n := min(len(got), len(want))
		match := true
		for i := 0; i < n; i++ {
			if want[i] != "*" && want[i] != got[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// GHCacheMoved says whether a form path is one of the keys a GitHub cache
// writes from its own reads (gh, parsed): a change there means the entity
// moved on GitHub, and the critics the cache drives are woken for it (#107).
func GHCacheMoved(path string) bool {
	top, _, _ := strings.Cut(path, ".")
	return top == "gh" || top == "parsed"
}
