package main

import (
	"github.com/jack-work/ebac/internal/pluginrun"
	"reflect"
	"testing"

	"github.com/jack-work/ebac/internal/identity"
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

// #80 (review GPT B1): ebac's GHE socket and its relay key are registered as grants from the wrapper's env, so the
// sandbox shows the socket only to GHE plugins and the key to none.
func TestGrantsRegisterTheGHESocketAndTheRelayKey(t *testing.T) {
	t.Setenv("EBAC_GHE_SOCKET", "/run/user/988/gh-relay/sock")
	t.Setenv("EBAC_RELAY_KEY", "/var/lib/relay-keys/ebac")
	gr := pluginGrants(globals{})
	if got := gr[pluginrun.GrantGHESocket]; !reflect.DeepEqual(got, []string{"/run/user/988/gh-relay/sock"}) {
		t.Fatalf("ghe-socket grant %v", got)
	}
	if got := gr[pluginrun.GrantRelayKey]; !reflect.DeepEqual(got, []string{"/var/lib/relay-keys/ebac"}) {
		t.Fatalf("relay-key grant %v", got)
	}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		for _, g := range pluginrun.Needs(p, nil) {
			if g == pluginrun.GrantRelayKey {
				t.Errorf("plugin %s needs ebac's relay key", p)
			}
		}
	}
}

// #102 review B1: ebacd's roster endpoint directory is a grant, so the sandbox hides it from every plugin (no plugin's
// Needs names it).
func TestGrantsRegisterTheRosterEndpoint(t *testing.T) {
	t.Setenv("EBAC_STATE", "/var/lib/ebac/.local/state/ebac")
	if got := pluginGrants(globals{})[pluginrun.GrantRosterEndpoint]; !reflect.DeepEqual(got, []string{"/var/lib/ebac/.local/state/ebac-endpoint"}) {
		t.Fatalf("roster-endpoint grant %v", got)
	}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		for _, g := range pluginrun.Needs(p, nil) {
			if g == pluginrun.GrantRosterEndpoint {
				t.Errorf("plugin %s needs the roster endpoint", p)
			}
		}
	}
}
