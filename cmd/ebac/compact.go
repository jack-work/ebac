package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/fleet"
	ebacform "github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/sdk/forge"
)

// cmdCompact rewrites a critic's form without comment bodies. It first
// deletes prs with a patch that carries no old value, because a normal
// delete record holds the deleted value and an oversized form cannot take
// one; then it writes the compact prs from what it read.
func cmdCompact(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("compact", flag.ExitOnError)
	name := fs.String("critic", "", "critic name")
	dry := fs.Bool("dry-run", false, "show the delete patch and stop")
	_ = fs.Parse(args)
	st, err := ebacform.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	f, err := st.FindCritic(ctx, *name)
	if err != nil {
		return err
	}
	if w, err := f.Critic(); err == nil && w.SourceName() == "github-author" {
		return compactAuthor(ctx, g, st, f, *dry)
	}
	if w, err := f.Critic(); err == nil {
		if me, err := forge.NewGH(g.gh, w.Host).Whoami(ctx); err == nil {
			st.Me = me
		}
	}
	return fleet.CompactForm(ctx, st, f, *dry)
}

// compactAuthor compacts an author watch: its round already keeps only the
// tracked recent window (authored, seen) and a number+head per untracked PR,
// so compacting is one round now, measured before and after.
func compactAuthor(ctx context.Context, g globals, st *ebacform.Store, f *ebacform.CriticForm, dry bool) error {
	w, _ := f.Critic()
	size := func(f *ebacform.CriticForm) (int, int) {
		all, _ := json.Marshal(f.Keys)
		var authored map[string]json.RawMessage
		_ = json.Unmarshal(f.Keys["authored"], &authored)
		return len(all), len(authored)
	}
	b, n := size(f)
	fmt.Printf("%s: form %s v%d is %d B, %d PRs in authored\n", w.Name, f.ID, f.Version, b, n)
	if dry {
		fmt.Println("dry run: the next round (or this command without --dry-run) keeps only tracked PRs")
		return nil
	}
	pl, err := newRunner(g)
	if err != nil {
		return err
	}
	p := &poll.Poller{Store: st, Fig: st.Fig, Plugins: pl, Out: roundOut(os.Stdout), GH: g.gh, Host: g.host}
	if err := p.Poll(ctx, w.Name); err != nil {
		return err
	}
	f2, err := st.ReadForm(ctx, f.ID)
	if err != nil {
		return err
	}
	b, n = size(f2)
	fmt.Printf("%s: form %s v%d is %d B, %d tracked PRs in authored\n", w.Name, f2.ID, f2.Version, b, n)
	return nil
}
