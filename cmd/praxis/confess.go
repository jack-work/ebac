package main

import (
	"context"
	"encoding/json"
	"flag"
	"strings"

	"github.com/jack-work/ebac/internal/praxis"
)

// RED stub: the confession verbs are not built yet.

type confessFlags struct{}

func confessFlagSet(f *confessFlags) *flag.FlagSet {
	fs := flag.NewFlagSet("confess", flag.ContinueOnError)
	fs.SetOutput(new(strings.Builder))
	return fs
}

func confessions(m map[string]any) ([]praxis.Confession, error) {
	v, ok := lookup(m, "praxis.confessions")
	if !ok {
		return nil, nil
	}
	b, _ := json.Marshal(v)
	var cs []praxis.Confession
	err := json.Unmarshal(b, &cs)
	return cs, err
}

func (a *App) cmdConfess(ctx context.Context, args []string) error  { return nil }
func (a *App) cmdRepraxis(ctx context.Context, args []string) error { return nil }
