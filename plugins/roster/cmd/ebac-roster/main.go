// ebac-roster is the roster plugin of ebac: it derives the figaro family's
// role registry from the aria list the core passes on stdin (aria-roster).
// It reaches nothing itself: no socket, no credential.
package main

import (
	roster "github.com/jack-work/ebac/plugins/roster"
	"github.com/jack-work/ebac/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Info{Name: "roster", Sources: []string{"aria-roster"}}, roster.Plugin{}.Handle)
}
