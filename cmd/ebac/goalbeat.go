package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
)

// goalBeatRole is a role form id (the core pings only @<hex>).
var goalBeatRole = regexp.MustCompile(`^@[0-9a-f]{8,32}$`)

// cmdAddGoalBeat mints a seat's goal beat (#137): it pings the seat's role
// only when one of the PRs on that role form's beat.goal_prs moves on the
// GitHub cache; its cadence is the backstop round. The role is its
// maintainer (the only role it may ping) and its inputs form (read only, one
// key): both are authority, so the critic runs only once the trusted config
// names them (a creation record keeps source and mode only).
func cmdAddGoalBeat(ctx context.Context, g globals, args []string) error {
	fs := newFlagSet("add-goal-beat")
	name := fs.String("name", "", "critic name, e.g. goal-beat-seat; the role form is ebac-<name>")
	role := fs.String("role", "", "the seat's role form (@id): its beat.goal_prs is the goal list, and the only role pinged")
	cache := fs.String("cache", "gh-cache", "the GitHub cache critic whose PR forms are diffed")
	repo := fs.String("repo", "", "the repo the goal list's numbers name (owner/name)")
	every := fs.Duration("every", 2*time.Hour, "backstop round (a moved goal PR wakes it between rounds)")
	_ = fs.Parse(args)
	if err := model.ValidName(*name); err != nil {
		return err
	}
	if !goalBeatRole.MatchString(*role) {
		return fmt.Errorf("--role %q: want a role form @<hex>", *role)
	}
	if !strings.Contains(*repo, "/") {
		return fmt.Errorf("--repo %q: want owner/name", *repo)
	}
	if *every < 30*time.Minute {
		return fmt.Errorf("--every %s: a backstop under 30m is a beat again; moves wake it", *every)
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	if _, err := st.LoadCritic(ctx, *name); err == nil {
		return fmt.Errorf("critic %q already exists", *name)
	}
	c, err := st.LoadCritic(ctx, *cache)
	if err != nil {
		return fmt.Errorf("--cache %s: %w", *cache, err)
	}
	if c.SourceName() != model.SourceGHCache {
		return fmt.Errorf("--cache %s: it is %s, not %s", *cache, c.SourceName(), model.SourceGHCache)
	}
	w := &model.Critic{Name: *name, Source: model.SourceGoalBeat, Host: c.Host, CreatedAt: time.Now().UTC(), FigaroSock: g.figaro,
		EverySec: int(every.Seconds()), Cache: *cache, DiscoverRepo: *repo, Maintainer: *role, InputsForm: *role, Stop: model.StopConditions{}}
	formID, err := st.Fig.FormNew(ctx, "ebac-"+*name)
	if err != nil {
		return fmt.Errorf("mint role form: %w", err)
	}
	w.FormID = formID
	if err := st.CreateCritic(ctx, w); err != nil {
		return err
	}
	fmt.Printf("goal beat %q: role %s, pings %s when a PR on its %s.%s moves on %s (%s), backstop every %s\n",
		*name, formID, *role, model.GoalBeatListKey, model.GoalBeatListField, *cache, *repo, *every)
	fmt.Printf("  it runs once the trusted config names it: %s: {\"maintainer\": %q, \"inputs_form\": %q} (a creation record holds neither)\n",
		formID, *role, *role)
	return nil
}
