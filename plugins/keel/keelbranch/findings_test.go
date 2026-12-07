//go:build findings

package keelbranch

import (
	"strings"
	"testing"

	keel "github.com/jack-work/ebac/plugins/keel/keel"
)

func TestFindingShortOrEmptyCommitClaimsEveryThread(t *testing.T) {
	var th keel.Thread
	th.Origin.Rev = "abcdef0123456789"
	for _, c := range []string{"", "a", "abc"} {
		if mineThread(th, "work/x/y", []string{c}) {
			t.Errorf("a %d-char commit %q claimed a thread anchored at %s", len(c), c, th.Origin.Rev)
		}
	}
	_ = strings.TrimSpace
}
