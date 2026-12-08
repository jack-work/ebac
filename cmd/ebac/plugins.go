package main

import (
	"github.com/jack-work/ebac/internal/pluginrun"
	"github.com/jack-work/ebac/sdk/bandhub"
	"github.com/jack-work/ebac/sdk/grants"
	"os"
	"path/filepath"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/fleet"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/identity"
	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"github.com/jack-work/ebac/sdk/forge"
)

// grants are this process's access grants, by the paths that carry them: the
// sandbox shows each plugin only the ones it needs (pluginrun.Needs).
func pluginGrants(g globals) pluginrun.Grants {
	gr := pluginrun.Grants{
		pluginrun.GrantFigaro:       {figaro.AngelusSocket()},
		pluginrun.GrantKeelEndpoint: {keelcfg.Socket()},
		pluginrun.GrantBandHub:      {bandhub.DefaultSocket},
		// Hides /run/band-grants (request and honor sockets) from every
		// plugin but org-approve's.
		pluginrun.GrantBandGrants: {grants.RequestSocket},
		// Never in any plugin's Needs: hidden from every plugin.
		pluginrun.GrantStampKey: {identity.KeyPath()},
	}
	// #102: ebacd's roster endpoint, in its own directory; in no plugin's Needs.
	if root, err := form.StateRoot(); err == nil {
		gr[pluginrun.GrantRosterEndpoint] = []string{fleet.RosterDir(root)}
	}
	if g.figaro != "" {
		gr[pluginrun.GrantFigaro] = append(gr[pluginrun.GrantFigaro], g.figaro)
	}
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		gr[pluginrun.GrantFigaro] = append(gr[pluginrun.GrantFigaro], filepath.Join(rt, "figaro", "angelus.sock"))
		gr[pluginrun.GrantCredCache] = []string{filepath.Join(rt, "ebac-cred")}
	}
	if s := os.Getenv("EBAC_BAND_CRED_SOCKET"); s != "" {
		gr[pluginrun.GrantBandCred] = []string{s}
	}
	// #80: ebac's GHE relay adapter socket (GHE plugins only) and its relay key (no plugin), both set by the fleet wrapper.
	if s := os.Getenv(forge.GHESocketEnv); s != "" {
		gr[pluginrun.GrantGHESocket] = []string{s}
	}
	if s := os.Getenv("EBAC_RELAY_KEY"); s != "" {
		gr[pluginrun.GrantRelayKey] = []string{s}
	}
	if d := pluginrun.GHConfigDir(); d != "" {
		gr[pluginrun.GrantGHConfig] = []string{d}
	}
	return gr
}

func newRunner(g globals) (*pluginrun.Runner, error) { return pluginrun.NewRunner(pluginGrants(g)) }
