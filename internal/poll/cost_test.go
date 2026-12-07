package poll

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// Every critic round that calls its plugin leaves one cost line: the upstream spend (GraphQL
// calls + points, REST calls), the forms the core wrote, minted and retired for it, figarod's RSS around it and
// its wall time. RED if call() stops adding the reply's spend to the running round, or the round leaves no line.
func TestRoundCostLineCarriesSpendAndRSS(t *testing.T) {
	dir := t.TempDir()
	w := &model.Critic{Name: "gh-cache", Source: model.SourceGHCache, Runtime: model.Runtime{Round: 7}}
	sp := []model.Spend{{Limit: "graphql", N: 9, Remaining: 4000, Calls: 3}, {Limit: "rest", N: 2, Remaining: -1, Calls: 2}}
	rss := []int64{5_000_000, 5_100_000}
	p := &Poller{Plugins: spendCaller{&plugin.Reply{Spend: sp}}, BackoffDir: dir, RSS: func() int64 { r := rss[0]; rss = rss[1:]; return r }}

	p.beginCost(w)
	if _, err := p.call(context.Background(), w, plugin.Request{Op: plugin.OpRound}); err != nil {
		t.Fatal(err)
	}
	p.cost.FormsWritten, p.cost.Minted, p.cost.Retired = 4, 1, 2 // as commitForm/writeChild count them
	p.endCost(nil)

	got := lastCost(dir, "gh-cache")
	if got == nil {
		t.Fatal("no cost line written for a round that called its plugin")
	}
	want := model.RoundCost{Critic: "gh-cache", Source: model.SourceGHCache, Round: 7, GraphQLCalls: 3, GraphQLPoints: 9, RESTCalls: 2,
		FormsWritten: 4, Minted: 1, Retired: 2, RSSBeforeKB: 5_000_000, RSSAfterKB: 5_100_000}
	got.At, got.WallMS = time.Time{}, 0
	if *got != want {
		t.Fatalf("cost line\n got %+v\nwant %+v", *got, want)
	}
}

// A round that never reached its plugin (stopped, archived, backing off) writes no line; a failed round writes one
// with its error. RED if a no-call round is recorded, or a failure is dropped.
func TestCostLineOnlyForRoundsThatCalled(t *testing.T) {
	dir := t.TempDir()
	w := &model.Critic{Name: "ledger-front", Source: "github-pr"}
	p := &Poller{Plugins: spendCaller{&plugin.Reply{}}, BackoffDir: dir, RSS: func() int64 { return 1 }}
	p.beginCost(w)
	p.endCost(nil)
	if c := lastCost(dir, "ledger-front"); c != nil {
		t.Fatalf("a round with no plugin call wrote %+v", *c)
	}
	p.beginCost(w)
	if _, err := p.call(context.Background(), w, plugin.Request{Op: plugin.OpRound}); err != nil {
		t.Fatal(err)
	}
	p.endCost(errors.New("plugin gh: unexpected EOF"))
	c := lastCost(dir, "ledger-front")
	if c == nil || c.Error != "plugin gh: unexpected EOF" {
		t.Fatalf("failed round: %+v", c)
	}
}

// The first line of a new UTC day rolls each earlier day up into cost/daily.jsonl once, with sums and the RSS
// peak; day files past costKeepDays are removed. RED if the roll-up is missing, repeated or mis-summed.
func TestCostDailyRollUp(t *testing.T) {
	dir := t.TempDir()
	d1 := time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC)
	for _, c := range []model.RoundCost{
		{At: d1, Critic: "gh-cache", GraphQLCalls: 2, GraphQLPoints: 3, RESTCalls: 1, FormsWritten: 5, Minted: 1, RSSBeforeKB: 10, RSSAfterKB: 40, WallMS: 100},
		{At: d1.Add(time.Minute), Critic: "gh-cache", GraphQLCalls: 1, GraphQLPoints: 1, Retired: 2, RSSBeforeKB: 30, RSSAfterKB: 20, WallMS: 50, Error: "x"},
	} {
		if err := writeCost(dir, c); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) // past costKeepDays by the time day 2 writes
	if err := writeCost(dir, model.RoundCost{At: old, Critic: "gh-cache", GraphQLCalls: 9}); err != nil {
		t.Fatal(err)
	}
	d2 := d1.Add(2 * time.Hour) // 12-04
	for i := 0; i < 2; i++ {
		if err := writeCost(dir, model.RoundCost{At: d2.Add(time.Duration(i) * time.Minute), Critic: "gh-cache", GraphQLCalls: 1}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "cost", "daily.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var days []model.CostDay
	for _, l := range lines {
		var cd model.CostDay
		if err := json.Unmarshal([]byte(l), &cd); err != nil {
			t.Fatal(err)
		}
		days = append(days, cd)
	}
	// Both earlier days roll up when 12-04's first line is written (11-01 first), each once.
	if len(days) != 2 || days[0].Day != "2026-11-01" || days[1].Day != "2026-12-03" {
		t.Fatalf("roll-ups %+v", days)
	}
	want := model.CostDay{Day: "2026-12-03", Critic: "gh-cache", Rounds: 2, Failed: 1, WallMS: 150, GraphQLCalls: 3, GraphQLPoints: 4,
		RESTCalls: 1, FormsWritten: 5, Minted: 1, Retired: 2, RSSMaxKB: 40}
	if days[1] != want {
		t.Fatalf("12-03 roll-up\n got %+v\nwant %+v", days[1], want)
	}
	if _, err := os.Stat(filepath.Join(dir, "cost", "gh-cache", "2026-11-01.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("a day file past %d days was kept (%v)", costKeepDays, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cost", "gh-cache", "2026-12-03.jsonl")); err != nil {
		t.Fatalf("a recent day file went: %v", err)
	}
	// A third day rolls only 12-04: 12-03 is marked rolled and never summed twice.
	if err := writeCost(dir, model.RoundCost{At: d2.Add(24 * time.Hour), Critic: "gh-cache"}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "cost", "daily.jsonl"))
	if n := strings.Count(string(b), `"day":"2026-12-03"`); n != 1 || !strings.Contains(string(b), `"day":"2026-12-04","critic":"gh-cache","rounds":2`) {
		t.Fatalf("after day 3 (12-03 rolled %d times):\n%s", n, b)
	}
}

// figarod's RSS is read from /proc by process name, the largest when several; another process is ignored, and no
// figarod reads 0. RED if it reads the wrong process or the wrong field.
func TestFigarodRSS(t *testing.T) {
	root := t.TempDir()
	mk := func(pid, comm, rss string) {
		d := filepath.Join(root, pid)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(d, "comm"), []byte(comm+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "status"), []byte("Name:\t"+comm+"\nVmPeak:\t 99999999 kB\nVmRSS:\t "+rss+" kB\n"), 0o644)
	}
	mk("12", "figaro", "700000")
	mk("34", "figarod", "6056576")
	mk("56", "figarod", "1000")
	_ = os.MkdirAll(filepath.Join(root, "self"), 0o755)
	old := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = old })
	if got := figarodRSS(); got != 6056576 {
		t.Fatalf("figarod RSS %d, want 6056576", got)
	}
	procRoot = t.TempDir()
	if got := figarodRSS(); got != 0 {
		t.Fatalf("no figarod read %d", got)
	}
}
