// ebac-gh is the GitHub plugin of ebac: pull request review (github-pr),
// author watches (github-author), release watches (github-releases) the scout (github-scout) the GitHub cache (github-cache) and goal beats (goal-beat). It speaks sdk/plugin on stdin/stdout.
package main

import (
	"context"

	"github.com/jack-work/ebac/plugins/github/internal/author"
	"github.com/jack-work/ebac/plugins/github/internal/ghcache"
	"github.com/jack-work/ebac/plugins/github/internal/goalbeat"
	"github.com/jack-work/ebac/plugins/github/internal/github"
	"github.com/jack-work/ebac/plugins/github/internal/releases"
	"github.com/jack-work/ebac/plugins/github/internal/scout"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Info{Name: "gh", Sources: []string{"github-pr", "github-author", model.SourceReleases, model.SourceScout, model.SourceGHCache, model.SourceGoalBeat}}, func(ctx context.Context, req plugin.Request) (*plugin.Reply, error) {
		forge.SetCredHost(req.CredHost, req.CredHostHelp)
		if req.Critic.SourceName() == model.SourceScout {
			return scout.Plugin{}.Handle(ctx, req)
		}
		if req.Critic.SourceName() == model.SourceGHCache {
			return ghcache.Plugin{}.Handle(ctx, req)
		}
		if req.Critic.SourceName() == model.SourceGoalBeat {
			return goalbeat.Plugin{}.Handle(ctx, req)
		}
		if req.Critic.SourceName() == model.SourceReleases {
			return releases.Plugin{}.Handle(ctx, req)
		}
		if req.Critic.SourceName() == "github-author" {
			return author.Plugin{}.Handle(ctx, req)
		}
		return github.Plugin{}.Handle(ctx, req)
	})
}
