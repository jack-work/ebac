package main

import (
	"github.com/gluck/ebac/internal/pluginrun"
	"reflect"
	"testing"

	"github.com/gluck/ebac/internal/identity"
)

// The stamp key is registered as a grant, so the sandbox hides it from every
// plugin (no plugin's Needs names it).
func TestGrantsRegisterTheStampKey(t *testing.T) {
	t.Setenv("EBAC_STAMP_KEY", "/var/lib/ebac/.local/state/ebac-stamp/stamp.key")
	if got := pluginGrants(globals{})[pluginrun.GrantStampKey]; !reflect.DeepEqual(got, []string{identity.KeyPath()}) {
		t.Fatalf("stamp-key grant %v", got)
	}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		for _, g := range pluginrun.Needs(p, nil) {
			if g == pluginrun.GrantStampKey {
				t.Errorf("plugin %s needs the stamp key", p)
			}
		}
	}
}

// #80 (review GPT B1): ebac's GHE socket and its rou2 key are registered as grants from the wrapper's env, so the
// sandbox shows the socket only to GHE plugins and the key to none.
func TestGrantsRegisterTheGHESocketAndTheRou2Key(t *testing.T) {
	t.Setenv("EBAC_GHE_SOCKET", "/run/user/988/gh-rou2/sock")
	t.Setenv("EBAC_ROU2_KEY", "/var/lib/rou2-keys-ebac/ebac")
	gr := pluginGrants(globals{})
	if got := gr[pluginrun.GrantGHESocket]; !reflect.DeepEqual(got, []string{"/run/user/988/gh-rou2/sock"}) {
		t.Fatalf("ghe-socket grant %v", got)
	}
	if got := gr[pluginrun.GrantRou2Key]; !reflect.DeepEqual(got, []string{"/var/lib/rou2-keys-ebac/ebac"}) {
		t.Fatalf("rou2-key grant %v", got)
	}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		for _, g := range pluginrun.Needs(p, nil) {
			if g == pluginrun.GrantRou2Key {
				t.Errorf("plugin %s needs ebac's rou2 key", p)
			}
		}
	}
}

// #102 review B1: ebacd's roster door directory is a grant, so the sandbox hides it from every plugin (no plugin's
// Needs names it).
func TestGrantsRegisterTheRosterDoor(t *testing.T) {
	t.Setenv("EBAC_STATE", "/var/lib/ebac/.local/state/ebac")
	if got := pluginGrants(globals{})[pluginrun.GrantRosterDoor]; !reflect.DeepEqual(got, []string{"/var/lib/ebac/.local/state/ebac-door"}) {
		t.Fatalf("roster-door grant %v", got)
	}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		for _, g := range pluginrun.Needs(p, nil) {
			if g == pluginrun.GrantRosterDoor {
				t.Errorf("plugin %s needs the roster door", p)
			}
		}
	}
}
