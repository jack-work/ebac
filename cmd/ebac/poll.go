package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/poll"
)

// ---------- poll ----------

func cmdPoll(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("poll", flag.ExitOnError)
	name := fs.String("critic", "", "critic name")
	dry := fs.Bool("dry-run", false, "reconcile and persist state, but never invoke figaro")
	all := fs.Bool("all", false, "poll every live critic in sequence")
	_ = fs.Parse(args)
	if *all && poll.Paused("") {
		fmt.Printf("poll --all: figaro bounce in progress (%s): skipped\n", poll.PauseFile)
		return nil
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	pl, err := newRunner(g)
	if err != nil {
		return err
	}
	p := &poll.Poller{Store: st, Fig: st.Fig, Plugins: pl, Out: roundOut(os.Stdout), DryRun: *dry, GH: g.gh, Host: g.host, BackoffDir: st.Root}
	if *all {
		ws, err := st.ListCritics(ctx)
		if err != nil {
			return err
		}
		var firstErr error
		for _, w := range ws {
			if w.Runtime.Archived {
				continue
			}
			if err := p.Poll(ctx, w.Name); err != nil {
				fmt.Fprintf(os.Stderr, "ebac: %v\n", err)
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		return firstErr
	}
	if *name == "" {
		return fmt.Errorf("--critic is required (or --all)")
	}
	return p.Poll(ctx, *name)
}
