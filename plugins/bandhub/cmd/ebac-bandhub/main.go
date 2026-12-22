// ebac-bandhub is the band-hub plugin of ebac: a studied mirror of the band
// hub's queues, nodes and dupes, slim (gatekeeper orders 2026-11-09). It speaks
// sdk/plugin on stdin/stdout.
package main

import (
	"context"

	"github.com/jack-work/ebac/plugins/bandhub/internal/bandstate"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Info{Name: "bandhub", Sources: []string{"band-hub"}}, func(ctx context.Context, req plugin.Request) (*plugin.Reply, error) {
		forge.SetCredHost(req.CredHost, req.CredHostHelp)
		return bandstate.Plugin{}.Handle(ctx, req)
	})
}
