package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
)

// cmdAddRoster mints the role roster (plugin ebac-roster): a role form the
// owner and ops study, derived from the aria store each round; no seat,
// never a wake (owner ask B, 2026-11-09).
func cmdAddRoster(ctx context.Context, g globals, args []string) error {
	fs := newFlagSet("add-roster")
	name := fs.String("name", "roles", "critic name; the role form is ebac-<name>")
	every := fs.Duration("every", time.Minute, "poll interval")
	_ = fs.Parse(args)
	if err := model.ValidName(*name); err != nil {
		return err
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	if _, err := st.LoadCritic(ctx, *name); err == nil {
		return fmt.Errorf("critic %q already exists", *name)
	}
	w := &model.Critic{Name: *name, Source: model.SourceRoster, CreatedAt: time.Now().UTC(),
		FigaroSock: g.figaro, EverySec: int(every.Seconds()), Stop: model.StopConditions{}}
	formID, err := st.Fig.FormNew(ctx, "ebac-"+*name)
	if err != nil {
		return fmt.Errorf("mint role form: %w", err)
	}
	w.FormID = formID
	if err := st.CreateCritic(ctx, w); err != nil {
		return err
	}
	if err := st.SeedTrigger(ctx, w); err != nil {
		return fmt.Errorf("critic created (role %s), but %w", w.FormID, err)
	}
	fmt.Printf("role roster %q: form %s (no seat; studiers: figaro study %s), every %s\n", *name, formID, formID, *every)
	return nil
}
