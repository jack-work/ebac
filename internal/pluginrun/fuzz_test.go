package pluginrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func FuzzInStore(f *testing.F) {
	for _, s := range []string{"/nix/store/abc-x/bin/ebac-x", "/nix/store", "/nix/store/", "/nix/store/../etc/x", "/nix/storeevil/x", "/nix/store//x", "nix/store/x", "/nix/store/./../../x", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		if !inStore(p) {
			return
		}
		c := filepath.Clean(p)
		if c+"/" == StoreRoot {
			return
		}
		if !strings.HasPrefix(c, StoreRoot) {
			t.Fatalf("inStore(%q) but its clean form %q is outside %s", p, c, StoreRoot)
		}
	})
}

func FuzzSandboxHideKeepsEndpointsApartFromHiddenGrants(f *testing.F) {
	f.Add([]byte{0, 1, 2, 0, 1, 2, 0, 1}, byte(0))
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0}, byte(1))
	f.Add([]byte{2, 2, 2, 2, 1, 1, 1, 1}, byte(2))
	f.Fuzz(func(t *testing.T, layout []byte, who byte) {
		if len(layout) < 8 {
			t.Skip()
		}
		base := t.TempDir()
		dirs := []string{filepath.Join(base, "run", "a"), filepath.Join(base, "run", "b"), filepath.Join(base, "run", "a", "inner")}
		for _, d := range dirs {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		grants := Grants{}
		order := []Grant{GrantFigaro, GrantBandCred, GrantCredCache, GrantKeelEndpoint, GrantBandGrants, GrantBandHub, GrantStampKey, GrantRosterEndpoint}
		for i, g := range order {
			p := filepath.Join(dirs[int(layout[i])%3], string(g)+".sock")
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			grants[g] = []string{p}
		}
		plugins := []string{"gh", "keel", "bandhub", "roster", "approve", "tomb", "teamslive", "unknown"}
		plugin := plugins[int(who)%len(plugins)]
		var c *model.Critic
		sb := &Sandbox{Bwrap: "bwrap", Grants: grants}
		hide, keep := sb.Hide(plugin, c), sb.Keep(plugin, c)
		figDir := filepath.Dir(grants[GrantFigaro][0])
		hidden := map[string]bool{}
		for _, h := range hide {
			hidden[h] = true
		}
		if !hidden[figDir] {
			t.Fatalf("figaro's directory %s is not hidden for %s: %v", figDir, plugin, hide)
		}
		for _, k := range keep {
			for _, h := range hide {
				if h != figDir && strings.HasPrefix(k, h+"/") {
					t.Fatalf("needed grant %s sits under hidden %s for %s", k, h, plugin)
				}
			}
		}
		need := map[Grant]bool{}
		for _, g := range Needs(plugin, c) {
			need[g] = true
		}
		for g, ps := range grants {
			if need[g] || g == GrantFigaro {
				continue
			}
			covered := hidden[filepath.Dir(ps[0])]
			if !covered {
				for _, k := range keep {
					if strings.HasPrefix(k, filepath.Dir(ps[0])+"/") || filepath.Dir(k) == filepath.Dir(ps[0]) {
						covered = true
					}
				}
			}
			if !covered {
				t.Fatalf("unneeded grant %s (%s) is neither hidden nor beside a needed endpoint for %s", g, ps[0], plugin)
			}
		}
	})
}
