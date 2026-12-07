package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/fleet"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
)

// ---------- CLI ----------

func cmdQueue(ctx context.Context, g globals, args []string) error {
	sub := "ls"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	fig := st.Fig
	defer fig.Close()
	if sub == "promote" {
		return queuePromote(ctx, g, st, args)
	}
	formID, err := fleet.QueueForm(ctx, fig)
	if err != nil {
		return err
	}

	switch sub {
	case "add":
		fs := newFlagSet("queue add")
		var prs stringList
		fs.Var(&prs, "pr", "PR url or owner/repo#number (repeatable)")
		prio := fs.Int("priority", 0, "higher goes first; ties break FIFO")
		mode := fs.String("mode", "", "override the queue's default mode")
		note := fs.String("note", "", "why this is queued")
		_ = fs.Parse(args)
		if len(prs) == 0 {
			return fmt.Errorf("give at least one --pr")
		}
		for _, raw := range prs {
			ref, err := model.ParsePRRef(raw)
			if err != nil {
				return err
			}
			it, err := fleet.Enqueue(ctx, st, fig, formID, ref.HostOf(g.host), ref, *prio, *mode, *note)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ebac: %v\n", err)
				continue
			}
			fmt.Printf("queued %s (priority %d, seq %d)\n", it.PRKey(), it.Priority, it.Seq)
		}
		return nil

	case "rm":
		if len(args) == 0 {
			return fmt.Errorf("give an item id (ebac queue ls)")
		}
		if err := fleet.RemoveItem(ctx, fig, formID, args[0]); err != nil {
			return err
		}
		fmt.Printf("removed %s\n", args[0])
		return nil

	case "config":
		fs := newFlagSet("queue config")
		max := fs.Int("max-active", -1, "ceiling on concurrent critics")
		mode := fs.String("mode", "", "default mode for promoted critics")
		outfit := fs.String("outfit", "", "default outfit for minted seats")
		issue := fs.String("issue-repo", "", "default issue repo")
		interval := fs.String("interval", "", "heartbeat for promoted critics")
		_ = fs.Parse(args)
		_, cfg, _, err := fleet.ReadQueue(ctx, fig, formID)
		if err != nil {
			return err
		}
		if *max >= 0 {
			cfg.MaxActive = *max
		}
		if *mode != "" {
			cfg.Mode = *mode
		}
		if *outfit != "" {
			cfg.Outfit = *outfit
		}
		if *issue != "" {
			cfg.IssueRepo = *issue
		}
		if *interval != "" {
			if _, err := time.ParseDuration(*interval); err != nil {
				return fmt.Errorf("--interval: %w", err)
			}
			cfg.Interval = *interval
		}
		if err := fig.SetJSON(ctx, formID, "config", cfg); err != nil {
			return err
		}
		fleet.DumpJSON(cfg)
		return nil

	case "ls":
		fs := newFlagSet("queue ls")
		asJSON := fs.Bool("j", false, "JSON")
		_ = fs.Parse(args)
		items, cfg, version, err := fleet.ReadQueue(ctx, fig, formID)
		if err != nil {
			return err
		}
		critics, _ := st.ListCritics(ctx)
		active := 0
		for _, c := range critics {
			if !c.Runtime.Archived {
				active++
			}
		}
		if *asJSON {
			fleet.DumpJSON(map[string]any{"form": formID, "version": version,
				"config": cfg, "active": active, "items": items})
			return nil
		}
		fmt.Printf("queue %s (v%d) — %d/%d active critics\n\n", formID, version, active, cfg.MaxActive)
		if len(items) == 0 {
			fmt.Println("empty (ebac queue add --pr <url>)")
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tPR\tPRIO\tSEQ\tSTATE\tCRITIC\tNOTE")
		for _, it := range items {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\n",
				it.ID, it.PRKey(), it.Priority, it.Seq, it.State, it.Critic, model.FirstLine(it.Note))
		}
		tw.Flush()
		return nil
	}
	return fmt.Errorf("unknown: ebac queue %s (add|ls|rm|config|promote)", sub)
}

// queuePromote is the 10-minute ebac-queue unit (#156). It finds the queue
// by name (FindForms) and never mints one, caps the forms its critic census
// may read, and ends every run with its figaro bill: one line of RPCs by
// method. A run over --rpc-cap, or a census over --max-reads, exits nonzero
// so the unit's failure is the alarm.
func queuePromote(ctx context.Context, g globals, st *form.Store, args []string) error {
	fs := newFlagSet("queue promote")
	dry := fs.Bool("dry-run", false, "decide, change nothing")
	maxReads := fs.Int("max-reads", 500, "most ebac forms the critic census may read")
	rpcCap := fs.Int("rpc-cap", 1200, "most figaro RPCs one run may make before it fails")
	_ = fs.Parse(args)
	if poll.Paused("") {
		fmt.Printf("queue promote: figaro bounce in progress (%s): skipped\n", poll.PauseFile)
		return nil
	}
	err := promoteOnce(ctx, g, st, *dry, *maxReads)
	return billRPCs(os.Stdout, figaro.RPCCounts(), *rpcCap, err)
}

func promoteOnce(ctx context.Context, g globals, st *form.Store, dry bool, maxReads int) error {
	found, err := fleet.FindForms(ctx, st.Fig, fleet.QueueFormName, "ebac.queue")
	if err != nil {
		return err
	}
	switch len(found) {
	case 0:
		fmt.Printf("queue promote: no queue form (ebac queue add mints it): nothing to promote\n")
		return nil
	case 1:
	default:
		return fmt.Errorf("%d forms claim kind ebac.queue (%s): resolve by hand", len(found), strings.Join(found, ", "))
	}
	st.CensusReadCap = maxReads
	pl, err := newRunner(g)
	if err != nil {
		return err
	}
	p := &fleet.Promoter{Store: st, Fig: st.Fig, FormID: found[0], GH: forge.NewGH(g.gh, g.host), Plugins: pl,
		Out: os.Stdout, Host: g.host, Dry: dry}
	_, err = p.Promote(ctx)
	return err
}

// billRPCs prints the run's figaro bill, "queue promote: N figaro rpc(s): m1 n1, m2 n2"
// (methods sorted), and fails a run over cap; a run's own error wins.
func billRPCs(w io.Writer, counts map[string]int, cap int, runErr error) error {
	methods := make([]string, 0, len(counts))
	total := 0
	for m, n := range counts {
		methods = append(methods, m)
		total += n
	}
	sort.Strings(methods)
	parts := make([]string, 0, len(methods))
	for _, m := range methods {
		parts = append(parts, fmt.Sprintf("%s %d", m, counts[m]))
	}
	fmt.Fprintf(w, "queue promote: %d figaro rpc(s): %s\n", total, strings.Join(parts, ", "))
	if runErr != nil {
		return runErr
	}
	if cap > 0 && total > cap {
		return fmt.Errorf("queue promote: %d figaro rpcs, over the cap of %d", total, cap)
	}
	return nil
}
