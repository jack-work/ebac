package model

import "testing"

func TestGHCacheWakesOnWriteFieldsAndTheirAncestorsOnly(t *testing.T) {
	for path, want := range map[string]bool{
		"gh.title": true, "gh.body": true, "gh.labels": true, "gh.draft": true,
		"gh.threads.00000001.resolved": true, "gh.threads.00000001.replies": true,
		"gh.threads.00000001.comments.00000002.body": true, "gh.comments.00000003.body": true,
		"want.comments.new.k1": true, "want.comments.new.k1.body": true, "ours.praxis_new.000000000001": true,
		// ancestors: a whole subtree written at once may hold a write field
		"gh": true, "gh.threads": true, "gh.comments.00000003": true, "want": true, "ours": true,
		// read-only and unknown keys never wake
		"gh.state": false, "gh.head": false, "gh.comments.00000003.author": false, "gh.threads.00000001.path": false,
		"sync.comment_new.k1": true, "sync.praxis_new.000000000001": true, "sync.comment_new": true,
		"sync":                       true, // an ancestor of the create records
		"sync.alarm.conflict.labels": false, "sync.at": false, "want.title": false, "want.create": false,
		"ours.other": false, "track": false, "": false, "gh.titles": false,
		// the PR body renderer (#92 P2): the slots, the enrollment, the PR create asks and their records
		"body": true, "body.summary": true, "prbody": true, "prbody.enrolled": true, "prbody.other": false,
		"ours.pr_new.p1": true, "ours.prbody_import.i1": true, "sync.pr_new.p1": true, "bodyx": false,
	} {
		if got := GHCacheWakes(path); got != want {
			t.Errorf("GHCacheWakes(%q) = %v, want %v", path, got, want)
		}
	}
}
