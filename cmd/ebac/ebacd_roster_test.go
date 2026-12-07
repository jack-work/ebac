package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/fleet"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/sched"
)

// ebacd's listing (#102): ONE census gives the scheduler its critics and the
// endpoint its roster, built at the listing's time; figaro is listed once.
func TestEbacdsListingRebuildsTheRosterItsEndpointAnswers(t *testing.T) {
	state := stateDir(t)
	fa, ids := critics30(t)
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	roster := &fleet.RosterServer{UID: os.Getuid()}
	ln, err := roster.Listen(fleet.RosterSock(state))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go roster.Serve(ctx, ln)
	at := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	ws, err := listAndRoster(ctx, st, roster, func() map[string]sched.Entry { return nil }, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 30 || fa.Calls(rpc.MethodList) != 1 {
		t.Fatalf("listing: %d critics, %d figaro lists; want 30 and 1", len(ws), fa.Calls(rpc.MethodList))
	}
	rep, err := fleet.AskRoster(ctx, fleet.RosterSock(state))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.BuiltAt.Equal(at) || len(rep.Critics) != 30 || rep.Critics[0].Critic != ids[0] {
		t.Fatalf("endpoint roster built %s with %d critics (first %q); want %s, 30, %s", rep.BuiltAt, len(rep.Critics), rep.Critics[0].Critic, at, ids[0])
	}
	if id, err := fleet.AskForm(ctx, fleet.RosterSock(state), ids[17]); err != nil || id != ids[17] {
		t.Fatalf("endpoint form of %s: %q %v", ids[17], id, err)
	}
}

// ebacd's roster can lag a minute: a form it names that now carries another
// critic is an error naming --live, never the other critic's page.
func TestShowRefusesAFormThatNoLongerCarriesTheCritic(t *testing.T) {
	state := stateDir(t)
	fa, ids := critics30(t)
	fakeEbacd(t, state, ids[3])
	_, err := stdoutOf(t, func() error {
		return cmdShow(context.Background(), globals{figaro: fa.Sock}, []string{"--critic", "gone"})
	})
	want := "ebac show: ebacd's roster names " + ids[3] + " for critic gone, which now carries " + ids[3] + " (ebac show --live --critic gone)"
	if err == nil || err.Error() != want {
		t.Fatalf("stale roster: %v; want %q", err, want)
	}
}
