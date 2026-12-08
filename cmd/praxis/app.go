package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/ebac/internal/praxis"
)

// App holds praxis's collaborators; tests replace Forms, Now, NewID and Sleep.
type App struct {
	Forms    Forms
	Register string // the gh-cache register form ref (default @ebac-gh-cache)
	Repo     string // owner/name, e.g. example/repo
	By       string // the requesting seat, recorded on a new-issue request
	Wait     time.Duration
	Poll     time.Duration
	Now      func() time.Time
	NewID    func() string
	Sleep    func(time.Duration)
	Out      io.Writer
	// lastTree is the stack repraxis loaded (reparent drops the piece from every other parent in it)
	lastTree map[int]praxis.Issue
}

// Dispatch runs one command line ("issue <verb> ...").
func (a *App) Dispatch(ctx context.Context, args []string) error {
	if len(args) < 2 || args[0] != "issue" {
		return errors.New("usage: praxis issue new|split|status|done|adopt|confess|repraxis ...")
	}
	verb, rest := args[1], args[2:]
	// #146b: --repo names the repository (it wins over PRAXIS_REPO); there is no installed default.
	repo, rest, err := takeRepo(rest)
	if err != nil {
		return err
	}
	if repo != "" {
		a.Repo = repo
	}
	// #146b: a value flag whose separate value starts with '-' is refused before anything runs ('--summary -h' filed
	// a real issue (12-04) with the summary '-h'); '--summary=-h' is the way to mean such a value.
	if err := refuseDashValues(verbFlagSet(verb), rest); err != nil {
		return err
	}
	// #146: with no repo only a real help request runs (a verb's own flag parse says ErrHelp); anything else is
	// refused before it can write a form.
	if a.Repo == "" {
		if asksHelp(verb, rest) {
			fmt.Fprint(a.Out, usage(verb))
			return errHelp
		}
		return errNoRepo
	}
	switch verb {
	case "new":
		err = a.cmdNew(ctx, rest)
	case "split":
		err = a.cmdSplit(ctx, rest)
	case "status":
		return a.cmdStatus(ctx, rest)
	case "done":
		return a.cmdDone(ctx, rest)
	case "adopt":
		err = a.cmdAdopt(ctx, rest)
	case "confess":
		err = a.cmdConfess(ctx, rest)
	case "repraxis":
		err = a.cmdRepraxis(ctx, rest)
	default:
		return fmt.Errorf("unknown verb %q (new|split|status|done|adopt|confess|repraxis)", verb)
	}
	// #146: -h / --help on new, split or adopt prints that verb's usage (every flag + an example) and succeeds.
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(a.Out, usage(verb))
		return errHelp
	}
	return err
}

// IssueForm is the child form the sync mints for issue n.
func (a *App) IssueForm(n int) string {
	_, name, _ := strings.Cut(a.Repo, "/")
	return fmt.Sprintf("@ebac-gh-cache-%s-issue-%d", strings.ToLower(name), n)
}

// loadIssue reads issue n's praxis group; ErrNoForm until the sync minted the form.
func (a *App) loadIssue(ctx context.Context, n int) (praxis.Issue, map[string]any, error) {
	m, err := a.Forms.Get(ctx, a.IssueForm(n))
	if err != nil {
		return praxis.Issue{}, nil, err
	}
	if _, ok := lookup(m, "praxis"); !ok {
		return praxis.Issue{Number: n}, m, nil
	}
	is, err := praxis.FromForm(m)
	if err != nil {
		return praxis.Issue{}, nil, fmt.Errorf("issue #%d praxis group: %w", n, err)
	}
	is.Number = n
	return is, m, nil
}

// parentState reads the parent's state for the validator (nil when no parent).
func (a *App) parentState(ctx context.Context, parent int) (*praxis.ParentState, error) {
	if parent == 0 {
		return nil, nil
	}
	p, m, err := a.loadIssue(ctx, parent)
	if err != nil {
		return nil, fmt.Errorf("parent #%d: %w", parent, err)
	}
	open := true
	if st, ok := lookup(m, "gh.state"); ok {
		open = !strings.EqualFold(fmt.Sprint(st), "closed")
	}
	return &praxis.ParentState{Number: parent, Open: open, Status: p.Status, N: p.N}, nil
}

// writePraxis writes one praxis key per field (the keys praxis.FromForm reads).
func (a *App) writePraxis(ctx context.Context, ref string, is praxis.Issue) error {
	for k, v := range praxisKeys(is) {
		if err := a.Forms.Set(ctx, ref, "praxis."+k, v); err != nil {
			return err
		}
	}
	// #164 r1 B1: an issue leaving resolved must not keep its stored reason (bad_reason); only a
	// stored key is deleted (figaro refuses deleting an absent one)
	if is.Reason == "" {
		m, err := a.Forms.Get(ctx, ref)
		if err != nil {
			return err
		}
		if _, stale := lookup(m, "praxis.reason"); stale {
			if err := a.Forms.Delete(ctx, ref, "praxis.reason"); err != nil {
				return err
			}
		}
	}
	return nil
}

// praxisKeys is the praxis group of an issue, as the form carries it.
func praxisKeys(is praxis.Issue) map[string]any {
	prs := is.PRs
	if prs == nil {
		prs = []int{}
	}
	children := is.Children
	if children == nil {
		children = []praxis.Child{}
	}
	m := map[string]any{
		"topic": is.Topic, "k": is.K, "n": is.N, "parent": is.Parent,
		"summary": is.Summary, "delivers": is.Delivers, "contract": is.Contract,
		"status": string(is.Status), "assignee": is.Assignee,
		"prs": prs, "children": children,
	}
	// the #94 quality keys, only those the issue carries (an older form has none)
	set := func(k string, v any, ok bool) {
		if ok {
			m[k] = v
		}
	}
	set("reason", is.Reason, is.Reason != "")
	set("live_change", is.LiveChange, is.LiveChange != "")
	set("repro", is.Repro, is.Repro != "")
	set("evidence", is.Evidence, is.Evidence != nil)
	set("files", is.Files, len(is.Files) > 0)
	set("verify", is.Verify, len(is.Verify) > 0)
	set("must_not_break", is.MustNotBreak, len(is.MustNotBreak) > 0)
	set("size", is.Size, is.Size != "")
	set("risks", is.Risks, len(is.Risks) > 0)
	set("assumptions", is.Assumptions, len(is.Assumptions) > 0)
	set("critical_paths", is.CriticalPaths, len(is.CriticalPaths) > 0)
	// #157 part B: the leaf sections
	set("needs", is.Needs, len(is.Needs) > 0)
	set("mutation", is.Mutation, is.Mutation != "")
	set("why", is.Why, is.Why != "")
	set("approach", is.Approach, is.Approach != "")
	// #165: the queue the sync posts the work entry on; a child inherits its parent's
	set("queue", is.Queue, is.Queue != "")
	return m
}

// ---- new ----

type newFlags struct {
	topic, summary, delivers, contractFile, assignee, queue string
	k, n, parent                                            int
	q                                                       qualityFlags
}

// qualityFlags are the #94 quality keys as praxis flags.
type qualityFlags struct {
	liveChange, reproFile, size        string
	mutation, why, approach            string
	needs                              []string
	evQuery, evWindow, evCounts        string
	files, verify, mustNotBreak, risks []string
	assumptions                        []praxis.Assumption
	criticalPaths                      []praxis.CriticalPath
}

func (q *qualityFlags) register(fs *flag.FlagSet) {
	add := func(dst *[]string) func(string) error {
		return func(s string) error { *dst = append(*dst, s); return nil }
	}
	fs.StringVar(&q.liveChange, "live-change", "", "yes|no: does it change live behaviour (required; yes needs --repro-file, --verify, --risk)")
	fs.StringVar(&q.reproFile, "repro-file", "", "Repro section body (file)")
	fs.StringVar(&q.evQuery, "evidence-query", "", "the query that finds the cases")
	fs.StringVar(&q.evWindow, "evidence-window", "", "the query's window")
	fs.StringVar(&q.evCounts, "evidence-counts", "", "the counts it returned")
	fs.Func("file", "a file it touches (repeatable)", add(&q.files))
	fs.Func("verify", "an exact command that proves it (repeatable)", add(&q.verify))
	fs.Func("must-not-break", "behaviour that must survive it (repeatable)", add(&q.mustNotBreak))
	fs.StringVar(&q.size, "size", "", "its size")
	fs.Func("risk", "what can go wrong (repeatable)", add(&q.risks))
	fs.Func("needs", "what it waits on, 'none' when nothing (repeatable; required on a piece)", add(&q.needs))
	fs.StringVar(&q.mutation, "mutation", "", "the change that must turn --verify red, and its revert; 'none: <reason>' for no code (required on a piece)")
	fs.StringVar(&q.why, "why", "", "why this piece exists (required on a piece)")
	fs.StringVar(&q.approach, "approach", "", "how it is done (required on a piece)")
	fs.Func("assumption", "'proven|unproven|refuted|text|ref' (ref optional; repeatable)", func(s string) error {
		p := strings.SplitN(s, "|", 3)
		if len(p) < 2 {
			return fmt.Errorf("assumption %q: want 'proof|text|ref'", s)
		}
		a := praxis.Assumption{Proof: praxis.Proof(strings.TrimSpace(p[0])), Text: strings.TrimSpace(p[1])}
		if len(p) == 3 {
			a.Ref = strings.TrimSpace(p[2])
		}
		q.assumptions = append(q.assumptions, a)
		return nil
	})
	fs.Func("critical-path", "'path|what changes|evidence' (repeatable)", func(s string) error {
		p := strings.SplitN(s, "|", 3)
		for len(p) < 3 {
			p = append(p, "")
		}
		q.criticalPaths = append(q.criticalPaths, praxis.CriticalPath{Path: strings.TrimSpace(p[0]), Change: strings.TrimSpace(p[1]), Evidence: strings.TrimSpace(p[2])})
		return nil
	})
}

// apply sets the quality keys on is (reading --repro-file).
func (q qualityFlags) apply(is *praxis.Issue) error {
	is.LiveChange = strings.TrimSpace(q.liveChange)
	if q.reproFile != "" {
		b, err := os.ReadFile(q.reproFile)
		if err != nil {
			return err
		}
		is.Repro = strings.TrimSpace(string(b))
	}
	if q.evQuery != "" || q.evWindow != "" || q.evCounts != "" {
		is.Evidence = &praxis.Evidence{Query: q.evQuery, Window: q.evWindow, Counts: q.evCounts}
	}
	is.Files, is.Verify, is.MustNotBreak, is.Risks = q.files, q.verify, q.mustNotBreak, q.risks
	is.Size, is.Assumptions, is.CriticalPaths = strings.TrimSpace(q.size), q.assumptions, q.criticalPaths
	is.Needs, is.Mutation = q.needs, strings.TrimSpace(q.mutation)
	is.Why, is.Approach = strings.TrimSpace(q.why), strings.TrimSpace(q.approach)
	return nil
}

func parseNew(args []string) (newFlags, error) {
	var f newFlags
	fs := newFlagSet(&f)
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	if fs.NArg() != 0 {
		return f, fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	return f, nil
}

// newFlagSet defines every 'issue new' flag; parseNew parses with it and usage renders it (#146).
func newFlagSet(f *newFlags) *flag.FlagSet {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&f.topic, "topic", "", "praxis topic, e.g. 'Effort ledger live'")
	fs.IntVar(&f.k, "k", 0, "position in the stack (1..n)")
	fs.IntVar(&f.n, "n", 0, "stack size")
	fs.IntVar(&f.parent, "parent", 0, "parent issue number")
	fs.StringVar(&f.summary, "summary", "", "one-line summary")
	fs.StringVar(&f.delivers, "delivers", "", "one-line Delivers")
	fs.StringVar(&f.contractFile, "contract-file", "", "Contract section body (file)")
	fs.StringVar(&f.assignee, "assignee", "", "GitHub login")
	fs.StringVar(&f.queue, "queue", "", "team queue form (@ and 32 hex) for the work entry; default: the parent's")
	f.q.register(fs)
	return fs
}

func (a *App) cmdNew(ctx context.Context, args []string) error {
	f, err := parseNew(args)
	if err != nil {
		return err
	}
	contract := ""
	if f.contractFile != "" {
		b, err := os.ReadFile(f.contractFile)
		if err != nil {
			return err
		}
		contract = strings.TrimSpace(string(b))
	}
	is := praxis.Issue{Topic: f.topic, K: f.k, N: f.n, Parent: f.parent, Summary: f.summary,
		Delivers: f.delivers, Contract: contract, Assignee: f.assignee, Status: praxis.Claimed, Queue: f.queue}
	if err := f.q.apply(&is); err != nil {
		return err
	}
	ps, err := a.parentState(ctx, is.Parent)
	if err != nil {
		return err
	}
	if is.Queue == "" && is.Parent != 0 {
		// #165: a child posts its work entry where its parent does
		pi, _, err := a.loadIssue(ctx, is.Parent)
		if err != nil {
			return fmt.Errorf("parent #%d: %w", is.Parent, err)
		}
		is.Queue = pi.Queue
	}
	n, form, err := a.newIssue(ctx, is, ps, "new")
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "#%d %s\n", n, form)
	return nil
}

// newIssue validates is against its parent's state ps, writes the register request, waits for
// the sync's answer and returns the issue number and its form.
func (a *App) newIssue(ctx context.Context, is praxis.Issue, ps *praxis.ParentState, trigger string) (int, string, error) {
	return a.askIssue(ctx, a.NewID(), is, ps, trigger)
}

func (a *App) askIssue(ctx context.Context, id string, is praxis.Issue, ps *praxis.ParentState, trigger string) (int, string, error) {
	if err := praxis.ValidateNew(is, ps); err != nil {
		return 0, "", err
	}
	is.ID = id
	req := praxisKeys(is)
	req["id"] = id
	delete(req, "prs")
	delete(req, "children")
	req["repo"] = a.Repo
	req["by"] = a.By
	req["trigger"] = trigger // #165b: the verb that asked (new or split): the work entry names it
	req["at"] = a.Now().UTC().Format(time.RFC3339)
	key := "ours.praxis_new." + id
	if err := a.Forms.Set(ctx, a.Register, key, req); err != nil {
		return 0, "", err
	}
	n, form, err := a.await(ctx, id)
	if err != nil {
		return 0, "", fmt.Errorf("request %s left on %s: %w", key, a.Register, err)
	}
	if err := a.Forms.Delete(ctx, a.Register, key); err != nil {
		return 0, "", err
	}
	return n, form, nil
}

// await polls the register for sync.praxis_new.<id> == created, or its alarm.
func (a *App) await(ctx context.Context, id string) (int, string, error) {
	deadline := a.Now().Add(a.Wait)
	made := 0
	for {
		m, err := a.Forms.Get(ctx, a.Register)
		if err != nil {
			return 0, "", err
		}
		if al, ok := lookup(m, "sync.alarm.praxis."+id); ok {
			b, _ := json.Marshal(al)
			return 0, "", fmt.Errorf("the sync refused the request: %s", b)
		}
		if v, ok := lookup(m, "sync.praxis_new."+id); ok {
			if r, ok := v.(map[string]any); ok && r["state"] == "created" {
				n, err := toInt(r["issue"])
				if err != nil {
					return 0, "", fmt.Errorf("sync.praxis_new.%s.issue: %w", id, err)
				}
				if form, _ := r["form"].(string); form != "" {
					return n, form, nil
				}
				made = n
			}
		}
		if !a.Now().Before(deadline) {
			if made != 0 {
				return made, "", nil
			}
			return 0, "", fmt.Errorf("no answer from the sync within %s", a.Wait)
		}
		a.Sleep(a.Poll)
	}
}

// ---- split ----

func (a *App) cmdSplit(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: praxis issue split <parent> --live-change yes|no --child-file c1.json --child-file c2.json [--child-file ...]")
	}
	if isHelpArg(args[0]) {
		return flag.ErrHelp
	}
	parent, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return fmt.Errorf("parent %q: %w", args[0], err)
	}
	var kids []string
	var live string
	fs := splitFlagSet(&kids, &live)
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if len(kids) < 2 {
		return errors.New("split needs at least two --child-file")
	}
	p, _, err := a.loadIssue(ctx, parent)
	if err != nil {
		return fmt.Errorf("parent #%d: %w", parent, err)
	}
	if p.K != 0 {
		// review r2 B2: a piece's n is its parent's stack size, not its own children count
		return fmt.Errorf("#%d is piece %d of %d: only an issue 0 splits; add a piece under it with praxis issue new", parent, p.K, p.N)
	}
	if len(p.Children) > 0 {
		// review B2: n counts every child; a second split would leave the first children past it
		return fmt.Errorf("parent #%d already has %d children: split once, add a piece with praxis issue new", parent, len(p.Children))
	}
	// #164: only a claimed issue splits (the transition table), refused before any child file is read or created
	if err := praxis.ValidateEdge(p.Status, praxis.Split); err != nil {
		return err
	}
	// #157: a child is created with every leaf section, so each comes as a JSON file
	specs := make([]praxis.Issue, len(kids))
	for i, path := range kids {
		b, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("child %d: %w", i+1, err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			return fmt.Errorf("child %d (%s): %w", i+1, path, err)
		}
		c, err := praxis.FromForm(map[string]any{"praxis": m})
		if err != nil {
			return fmt.Errorf("child %d (%s): %w", i+1, path, err)
		}
		if strings.TrimSpace(c.Summary) == "" || strings.TrimSpace(c.Delivers) == "" {
			return fmt.Errorf("child %d (%s): summary and delivers are required", i+1, path)
		}
		specs[i] = c
	}
	ps, err := a.parentState(ctx, parent)
	if err != nil {
		return err
	}
	ps.N = len(kids)
	p.N = len(kids)
	for i := range specs {
		child := &specs[i]
		child.Number, child.Topic, child.K, child.N, child.Parent = 0, p.Topic, i+1, len(kids), parent
		child.Status, child.PRs, child.Children = praxis.Claimed, nil, nil
		child.Summary, child.Delivers = strings.TrimSpace(child.Summary), strings.TrimSpace(child.Delivers)
		if strings.TrimSpace(child.LiveChange) == "" {
			child.LiveChange = strings.TrimSpace(live)
		}
		if child.Queue == "" {
			child.Queue = p.Queue // #165: each child's work entry goes on its parent's queue
		}
		// every child is checked before any is created: a bad third child leaves no orphan first two
		if err := praxis.ValidateNew(*child, ps); err != nil {
			return fmt.Errorf("child %d/%d (%s): %w", i+1, len(kids), kids[i], err)
		}
	}
	ref := a.IssueForm(parent)
	ids := make([]string, len(specs))
	for i, child := range specs {
		ids[i] = a.NewID()
		p.Children = append(p.Children, praxis.Child{K: i + 1, Summary: child.Summary, Status: child.Status, ID: ids[i], State: praxis.ChildPending})
	}
	if err := a.writePraxis(ctx, ref, p); err != nil {
		return err
	}
	for i := range specs {
		n, form, err := a.askIssue(ctx, ids[i], specs[i], ps, "split")
		if err != nil {
			return fmt.Errorf("child %d/%d (left pending on #%d): %w", i+1, len(kids), parent, err)
		}
		p.Children[i].Number = n
		if form != "" {
			p.Children[i].Form, p.Children[i].State = form, ""
		}
		if err := a.Forms.Set(ctx, ref, "praxis.children", p.Children); err != nil {
			return err
		}
		fmt.Fprintf(a.Out, "#%d %s\n", n, form)
	}
	return a.Forms.Set(ctx, ref, "praxis.status", string(praxis.Split))
}

// ---- status / done ----

func parsePRs(args []string) ([]int, []string, error) {
	var prs []int
	fs := prsFlagSet(&prs)
	if err := fs.Parse(args); err != nil {
		return nil, nil, err
	}
	return prs, fs.Args(), nil
}

// prsFlagSet defines the flags of 'issue status' and 'issue done'.
func prsFlagSet(prs *[]int) *flag.FlagSet {
	fs := flag.NewFlagSet("prs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Func("pr", "PR number", func(s string) error {
		n, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
		if err != nil {
			return err
		}
		*prs = append(*prs, n)
		return nil
	})
	return fs
}

func (a *App) setStatus(ctx context.Context, n int, st praxis.Status, prs []int) error {
	is, _, err := a.loadIssue(ctx, n)
	if err != nil {
		return fmt.Errorf("issue #%d: %w", n, err)
	}
	// #164: only an edge of the transition table, refused before any write
	if err := praxis.ValidateEdge(is.Status, st); err != nil {
		return err
	}
	is.Status = st
	for _, p := range prs {
		if !containsInt(is.PRs, p) {
			is.PRs = append(is.PRs, p)
		}
	}
	ps, err := a.parentState(ctx, is.Parent)
	if err != nil {
		return err
	}
	if err := praxis.Validate(is, ps); err != nil {
		return err
	}
	return a.writePraxis(ctx, a.IssueForm(n), is)
}

func (a *App) cmdStatus(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: praxis issue status <n> <status> [--pr N ...]")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return err
	}
	st, err := parseStatus(args[1])
	if err != nil {
		return err
	}
	prs, rest, err := parsePRs(args[2:])
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	return a.setStatus(ctx, n, st, prs)
}

func (a *App) cmdDone(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: praxis issue done <n> [--pr N ...]")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return err
	}
	prs, rest, err := parsePRs(args[1:])
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return fmt.Errorf("unexpected arguments %q", rest)
	}
	return a.setStatus(ctx, n, praxis.Done, prs)
}

// ---- adopt ----

// cmdAdopt writes praxis.* for an existing issue from a JSON spec (the keys
// praxis.FromForm reads). Refuses until the sync has minted the issue's form.
func (a *App) cmdAdopt(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: praxis issue adopt <n> --spec FILE")
	}
	if isHelpArg(args[0]) {
		return flag.ErrHelp
	}
	n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return err
	}
	var spec string
	fs := adoptFlagSet(&spec)
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if spec == "" {
		return errors.New("adopt needs --spec FILE")
	}
	b, err := os.ReadFile(spec)
	if err != nil {
		return err
	}
	var g map[string]any
	if err := json.Unmarshal(b, &g); err != nil {
		return fmt.Errorf("%s: %w", spec, err)
	}
	if _, err := a.Forms.Get(ctx, a.IssueForm(n)); err != nil {
		return fmt.Errorf("issue #%d: the sync has not minted its form yet: %w", n, err)
	}
	if _, nested := g["praxis"]; !nested {
		g = map[string]any{"praxis": g}
	}
	is, err := praxis.FromForm(g)
	if err != nil {
		return fmt.Errorf("%s: %w", spec, err)
	}
	is.Number = n
	ps, err := a.parentState(ctx, is.Parent)
	if err != nil {
		return err
	}
	if err := praxis.ValidateUpdate(is, ps); err != nil { // #157 part B: an adopted leaf carries its sections
		return err
	}
	return a.writePraxis(ctx, a.IssueForm(n), is)
}

// ---- helpers ----

func parseStatus(s string) (praxis.Status, error) {
	for _, st := range praxis.Statuses {
		if string(st) == s {
			return st, nil
		}
	}
	return "", fmt.Errorf("status %q: want one of %v", s, praxis.Statuses)
}

func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func toInt(v any) (int, error) {
	switch t := v.(type) {
	case float64:
		return int(t), nil
	case int:
		return t, nil
	case json.Number:
		i, err := t.Int64()
		return int(i), err
	case string:
		return strconv.Atoi(t)
	}
	return 0, fmt.Errorf("not a number: %v", v)
}
