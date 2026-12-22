package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jack-work/ebac/internal/budget"
	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/fleet"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/otel"
	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/internal/sched"
	"github.com/jack-work/ebac/internal/systemd"
	"github.com/jack-work/ebac/internal/wake"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
)

// ---------- daemon (ebacd) ----------

// DaemonConfig is ebacd's configuration file (default /etc/ebac/config.json,
// rendered by the system flake from step 3 of the rework; until then absent,
// and the defaults below apply).
type DaemonConfig struct {
	Budget budget.Config `json:"budget"`
}

// DefaultDaemonConfig: ebac's share of the GHE account (ebac-owner 11-19):
// GraphQL 40 points/h, burst 10, every GitHub round defers while the account
// has under 1000 points left; REST 600 calls/h, burst 60.
func DefaultDaemonConfig() DaemonConfig {
	host := forge.CredHost()
	if host == "" {
		return DaemonConfig{}
	}
	return DaemonConfig{Budget: builtInBudget(host)}
}

func builtInBudget(host string) budget.Config {
	return budget.Config{Credentials: map[string]map[string]budget.Limit{
		"github:" + host: {
			"graphql": {PerHour: 40, Burst: 10, Floor: 1000},
			"rest":    {PerHour: 600, Burst: 60},
		},
	}}
}

// loadDaemonConfig reads path; a missing file is the defaults, a bad one is
// an error (ebacd refuses to start on a config it cannot read).
func loadDaemonConfig(path string) (DaemonConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultDaemonConfig(), nil
	}
	if err != nil {
		return DaemonConfig{}, err
	}
	var c DaemonConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return DaemonConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// MaxListFailures: ebacd exits non-zero after this many critic listings fail
// in a row (one a second), so Restart=always starts it afresh; a transport
// failure also drops the figaro connection at once so the next tick re-dials.
// 11-19: a figaro bounce closed ebacd's cached connection and every tick
// failed "connection closed" until a restart.
const MaxListFailures = 60

// figaroGuard re-dials figaro after a transport failure and counts listings
// that fail in a row.
type figaroGuard struct {
	reset func() error // drops the angelus and call connections, keeps the follow connection (figaro.Figaro.ResetCalls)
	fails int
}

// listed records one listing's outcome and says whether ebacd must exit.
func (g *figaroGuard) listed(err error) error {
	if err == nil {
		g.fails = 0
		return nil
	}
	g.fails++
	if figaro.Unavailable(err) {
		_ = g.reset()
	}
	if g.fails >= MaxListFailures {
		return fmt.Errorf("figaro unreachable for %d listings in a row (last: %v): exiting so the unit restarts", g.fails, err)
	}
	return nil
}

// DaemonCallConns is ebacd's call pool (#100).
const DaemonCallConns = 2

func cmdDaemon(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	cfgPath := fs.String("config", form.TrustedPath, "ebacd configuration (budgets); absent = the built-in defaults")
	pool := fs.Int("pool", sched.DefaultPool, "rounds run at once")
	timeout := fs.Duration("round-timeout", sched.DefaultRoundTimeout, "a round past this is killed and its pool slot released")
	_ = fs.Parse(args)

	cfg, err := loadDaemonConfig(*cfgPath)
	if err != nil {
		return err
	}
	fig := figaro.NewFigaro(g.figaro)
	// ebacd's rounds run in parallel: two call connections, so one slow call
	// does not queue the rest (#100: with the angelus and follow connections,
	// four in all, whatever the number of forms).
	fig.CallConns = DaemonCallConns
	st, err := form.NewStore(fig)
	if err != nil {
		return err
	}
	pl, err := newRunner(g)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()

	if retired, err := systemd.RetireCriticTimers(); err != nil {
		fmt.Printf("ebacd: retiring per-critic timers: %v (retired so far: %v)\n", err, retired)
	} else if len(retired) > 0 {
		fmt.Printf("ebacd: retired %d per-critic timer(s): %v\n", len(retired), retired)
	}
	ledger, err := budget.Open(cfg.Budget, filepath.Join(st.Root, "budget.json"), time.Now)
	if err != nil {
		fmt.Printf("ebacd: %v\n", err) // starts with empty buckets: it errs toward spending less
	}

	guard := &figaroGuard{reset: st.Fig.ResetCalls}
	var fatal error
	base := poll.Poller{Store: st, Fig: st.Fig, Plugins: pl, Out: os.Stdout, GH: g.gh, Host: g.host, BackoffDir: st.Root,
		OTel: otel.New(os.Getenv("EBAC_OTLP_ENDPOINT"))} // the node's agent, e.g. http://127.0.0.1:4318; unset exports nothing
	// #102: every listing also rebuilds the roster ebac ls and ebac show
	// answer from, over ebacd's endpoint, instead of listing figaro themselves.
	roster := &fleet.RosterServer{UID: os.Getuid()}
	var s *sched.Scheduler
	roster.Entries = func() map[string]sched.Entry { return s.Snapshot() }
	s = &sched.Scheduler{
		List: func(ctx context.Context) ([]*model.Critic, error) {
			ws, err := listAndRoster(ctx, st, roster, func() map[string]sched.Entry { return s.Snapshot() }, time.Now)
			if f := guard.listed(err); f != nil {
				fatal = f
			}
			return ws, err
		},
		Run: func(ctx context.Context, name string, settle func([]model.Spend)) (bool, error) {
			p := base // one Poller per round: OnSpend settles THIS round's grant
			p.OnSpend = settle
			err := p.Poll(ctx, name)
			return p.Quiet(), err
		},
		End: func(ctx context.Context, w *model.Critic, reason string) error {
			p := base
			return p.End(ctx, w, reason)
		},
		Follow: func(ctx context.Context, id string) (string, bool, string, error) {
			return fleet.FollowRole(ctx, st.Fig.Form, id)
		},
		Repoint: func(ctx context.Context, w *model.Critic, from, to string) error {
			forms, err := fleet.ListForms(ctx, st.Fig)
			if err != nil {
				return err
			}
			_, err = fleet.Repoint(ctx, st, forms, fleet.RepointReq{From: from, To: to, Only: w.Name})
			return err
		},
		Warn: func(ctx context.Context, w *model.Critic, at time.Time) error {
			p := base
			return p.WarnEnd(ctx, w, at)
		},
		Ledger:       ledger,
		Now:          time.Now,
		Jitter:       func(d time.Duration) time.Duration { return time.Duration(rand.Int64N(int64(d) + 1)) },
		Pool:         *pool,
		RoundTimeout: *timeout,
		Out:          os.Stdout,
	}
	// A3 write-on-change: every github-cache entity form is followed; a
	// seat's change to a write field runs that entity's write within 2 s.
	// #107: the same follows drive the review critics a cache drives: a
	// moved entity wakes each of them for that PR (cacheWaker).
	cw := &cacheWaker{ReadGH: func(ctx context.Context, id string) (json.RawMessage, error) {
		f, err := st.ReadForm(ctx, id)
		if err != nil {
			return nil, err
		}
		return f.Keys["gh"], nil
	}, Wake: s.Wake, Out: os.Stdout}
	watch := &wake.Watcher{Follow: st.Fig.FollowForm, Wake: s.Wake, Moved: cw.Moved, Out: os.Stdout}
	base.Rewake = s.WakeAt // the PR body renderer's settle (Reply.Rewake); Run copies base per round
	defer watch.Close()
	s.Watch = func(ctx context.Context, ws []*model.Critic) {
		cw.Sync(ws)
		watch.Sync(ctx, ws)
	}
	fmt.Printf("ebacd: scheduling (pool %d, round deadline %s, budget %s, trusted %s)\n", *pool, *timeout, *cfgPath, form.TrustedPath)
	endpoint := fleet.RosterSock(st.Root)
	ln, err := roster.Listen(endpoint)
	if err != nil {
		return fmt.Errorf("ebacd: roster endpoint %s: %w", endpoint, err)
	}
	go roster.Serve(ctx, ln)
	fmt.Printf("ebacd: roster endpoint %s\n", endpoint)

	beatID := ""
	beat := func() {
		b := sched.Beat{At: time.Now().UTC(), EveryS: int(sched.BeatEvery.Seconds()), Critics: s.Snapshot(), Buckets: ledger.Levels()}
		id, err := writeBeat(ctx, st.Fig, sched.BeatKind, fleet.BeatName, beatID, b)
		if err != nil {
			fmt.Printf("ebacd: heartbeat: %v\n", err)
			return
		}
		beatID = id
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	hb := time.NewTicker(sched.BeatEvery)
	defer hb.Stop()
	s.Tick(ctx)
	beat()
	for {
		select {
		case <-ctx.Done():
			fmt.Printf("ebacd: stopping; waiting for running rounds\n")
			s.Wait()
			return nil
		case <-tick.C:
			s.Tick(ctx)
			if fatal != nil {
				fmt.Printf("ebacd: %v\n", fatal)
				stop()
				s.Wait()
				return fatal
			}
		case <-hb.C:
			beat()
		}
	}
}

// listAndRoster is ebacd's listing (#102): ONE census gives the critics the
// scheduler runs and the roster the endpoint answers, judged against ebacd's own
// heartbeat (entries is the scheduler's, as the beat form carries them).
func listAndRoster(ctx context.Context, st *form.Store, roster *fleet.RosterServer, entries func() map[string]sched.Entry, now func() time.Time) ([]*model.Critic, error) {
	c, err := st.Census(ctx)
	if err != nil {
		return nil, err
	}
	ws := st.CriticsOf(c)
	at := now()
	beat := &sched.Beat{At: at.UTC(), EveryS: int(sched.BeatEvery.Seconds()), Critics: entries()}
	rows, sum := fleet.RosterOf(ctx, ws, form.BrokenOf(c), c, fleet.CensusSeats{C: c, Fig: st.Fig}, beat, nil, "", at)
	forms := rosterForms(c, ws)
	roster.Set(rows, sum, forms, at)
	return ws, nil
}

// rosterForms is the endpoint's critic -> form map. A name two forms claim is
// left out (#156b review B3): the endpoint then answers no form, the CLI falls
// back to the census, and the census refuses naming both forms, instead of a
// verb quietly acting on the claimant the scheduler happened to keep.
func rosterForms(c *form.Census, ws []*model.Critic) map[string]string {
	claims := map[string]int{}
	for _, f := range c.Critics() {
		if w, err := f.Critic(); err == nil {
			claims[w.Name]++
		}
	}
	forms := make(map[string]string, len(ws))
	for _, w := range ws {
		if claims[w.Name] == 1 {
			forms[w.Name] = w.FormID
		}
	}
	return forms
}

// writeBeat writes the heartbeat to its form (kind ebac.daemon, minted once),
// finding it again if it is gone.
func writeBeat(ctx context.Context, fig *figaro.Figaro, kind, name, id string, b sched.Beat) (string, error) {
	if id == "" {
		found, err := fleet.FindForms(ctx, fig, name, kind)
		if err != nil {
			return "", err
		}
		switch len(found) {
		case 0:
			if id, err = fig.FormNew(ctx, name); err != nil {
				return "", err
			}
			if err := fig.SetJSON(ctx, id, "kind", kind); err != nil {
				return "", err
			}
		case 1:
			id = found[0]
		default:
			return "", fmt.Errorf("%d forms claim kind %s (%v): remove the stale ones", len(found), kind, found)
		}
	}
	if err := fig.SetJSON(ctx, id, "beat", b); err != nil {
		if errors.Is(err, figaro.ErrFormGone) {
			return "", err // the next beat finds or mints it again
		}
		return id, err
	}
	return id, nil
}
