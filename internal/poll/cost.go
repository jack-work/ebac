package poll

// cost.go: the cost of every critic round (the baseline before the GitHub
// critics are consolidated). Each round that called its plugin appends one JSON line to
// <state>/cost/<critic>/<UTC day>.jsonl and keeps it as the critic's
// runtime.cost_last (riding the next round's own save: no extra figaro write).
// The first line of a new day rolls the critic's previous day up into
// <state>/cost/daily.jsonl; day files older than costKeepDays are removed.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

// costKeepDays is how many day files of round lines a critic keeps.
const costKeepDays = 14

// procRoot is where figarodRSS looks for processes (tests point it elsewhere).
var procRoot = "/proc"

// addSpend adds one plugin call's reported spend to the round's cost.
func addSpend(c *model.RoundCost, spent []model.Spend) {
	if c == nil {
		return
	}
	for _, s := range spent {
		switch s.Limit {
		case "graphql":
			c.GraphQLPoints += s.N
			c.GraphQLCalls += s.Calls
		case "rest":
			calls := s.Calls
			if calls == 0 {
				calls = int(s.N) // REST spend is counted in calls
			}
			c.RESTCalls += calls
		}
	}
}

// figarodRSS is the largest VmRSS (kB) of a process named figarod under
// procRoot; 0 when none is readable (another uid with hidepid, or no daemon).
func figarodRSS() int64 {
	ents, err := os.ReadDir(procRoot)
	if err != nil {
		return 0
	}
	var best int64
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "figarod" {
			continue
		}
		if kb := vmRSS(filepath.Join(procRoot, e.Name(), "status")); kb > best {
			best = kb
		}
	}
	return best
}

func vmRSS(status string) int64 {
	f, err := os.Open(status)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				n, _ := strconv.ParseInt(fields[0], 10, 64)
				return n
			}
		}
	}
	return 0
}

func costDir(stateDir, critic string) string { return filepath.Join(stateDir, "cost", critic) }

// writeCost appends c to its day file; when that file is new it first rolls
// the critic's earlier day files up into daily.jsonl (once each: a rolled day
// is marked by its .rolled sibling) and removes day files past costKeepDays.
func writeCost(stateDir string, c model.RoundCost) error {
	if stateDir == "" || c.Critic == "" {
		return nil
	}
	dir := costDir(stateDir, c.Critic)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	day := c.At.UTC().Format("2006-01-02")
	path := filepath.Join(dir, day+".jsonl")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := rollUp(stateDir, c.Critic, day, c.At); err != nil {
			return fmt.Errorf("cost roll-up: %w", err)
		}
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// rollUp writes one CostDay line to daily.jsonl for every day file of the
// critic before today that has not been rolled, and removes old day files.
func rollUp(stateDir, critic, today string, now time.Time) error {
	dir := costDir(stateDir, critic)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var days []string
	for _, e := range ents {
		if d, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && d < today {
			days = append(days, d)
		}
	}
	sort.Strings(days)
	cutoff := now.UTC().AddDate(0, 0, -costKeepDays).Format("2006-01-02")
	for _, d := range days {
		marker := filepath.Join(dir, d+".rolled")
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			cd, err := sumDay(filepath.Join(dir, d+".jsonl"), critic, d)
			if err != nil {
				return err
			}
			if err := appendJSON(filepath.Join(stateDir, "cost", "daily.jsonl"), cd); err != nil {
				return err
			}
			if err := os.WriteFile(marker, nil, 0o644); err != nil {
				return err
			}
		}
		if d < cutoff {
			_ = os.Remove(filepath.Join(dir, d+".jsonl"))
			_ = os.Remove(marker)
		}
	}
	return nil
}

func sumDay(path, critic, day string) (model.CostDay, error) {
	cd := model.CostDay{Day: day, Critic: critic}
	f, err := os.Open(path)
	if err != nil {
		return cd, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var c model.RoundCost
		if json.Unmarshal(sc.Bytes(), &c) != nil {
			continue // a torn line (a crash mid-append) is skipped, never fatal
		}
		cd.Rounds++
		if c.Error != "" {
			cd.Failed++
		}
		cd.WallMS += c.WallMS
		cd.GraphQLCalls += c.GraphQLCalls
		cd.GraphQLPoints += c.GraphQLPoints
		cd.RESTCalls += c.RESTCalls
		cd.FormsWritten += c.FormsWritten
		cd.Minted += c.Minted
		cd.Retired += c.Retired
		cd.RSSMaxKB = max(cd.RSSMaxKB, c.RSSBeforeKB, c.RSSAfterKB)
	}
	return cd, sc.Err()
}

func appendJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// lastCost is the critic's newest round line (today's file, else the newest
// earlier one), or nil.
func lastCost(stateDir, critic string) *model.RoundCost {
	if stateDir == "" {
		return nil
	}
	dir := costDir(stateDir, critic)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".jsonl") {
			files = append(files, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			var c model.RoundCost
			if json.Unmarshal([]byte(lines[i]), &c) == nil && c.Critic != "" {
				return &c
			}
		}
	}
	return nil
}

// countWrite counts one figaro form write of the running round: a child or
// board write that changed the form, a role-form key commit, and the critic
// form's own round and runtime saves.
func (p *Poller) countWrite() {
	if p.cost != nil {
		p.cost.FormsWritten++
	}
}

// beginCost starts the round's cost record.
func (p *Poller) beginCost(w *model.Critic) {
	rss := p.RSS
	if rss == nil {
		rss = figarodRSS
	}
	p.cost = &model.RoundCost{At: time.Now().UTC(), Critic: w.Name, Source: w.SourceName(), Round: w.Runtime.Round, RSSBeforeKB: rss()}
	p.costStart = time.Now()
	p.costCalled = false
}

// endCost closes the round's record: written only when the round called its
// plugin (a skipped, stopped or archived round costs nothing to record). A
// failure to write is said, never fails the round.
func (p *Poller) endCost(err error) {
	c := p.cost
	p.cost = nil
	if c == nil || !p.costCalled {
		return
	}
	rss := p.RSS
	if rss == nil {
		rss = figarodRSS
	}
	c.WallMS = time.Since(p.costStart).Milliseconds()
	c.RSSAfterKB = rss()
	if err != nil {
		c.Error = err.Error()
		if len(c.Error) > 300 {
			c.Error = c.Error[:300]
		}
	}
	if werr := writeCost(p.BackoffDir, *c); werr != nil && p.Out != nil {
		fmt.Fprintf(p.Out, "%s: cost line: %v\n", c.Critic, werr)
	}
}
