package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jack-work/ebac/internal/praxis"
)

// The CONFESSION step (August: praxis -> confession -> re-praxis): `issue confess` records how the work
// differs from an issue's plan and the restructure that makes the plan true again; `issue repraxis`
// applies that restructure through the praxis edges onto the existing hierarchy. praxis still never
// calls GitHub: a PR's body and threads come from its gh-cache form, its changed files from a list
// the caller made from the merged commit (git diff --name-only).

type confessFlags struct {
	pr            int
	changedFrom   string
	trigger       string
	ops           string
	noRestructure string
	notes         multiFlag
	jsonOut       bool
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func confessFlagSet(f *confessFlags) *flag.FlagSet {
	fs := flag.NewFlagSet("confess", flag.ContinueOnError)
	fs.IntVar(&f.pr, "pr", 0, "the merged PR measured against the issue's plan")
	fs.StringVar(&f.changedFrom, "changed-from", "", "file: the PR's changed paths, one per line (git diff --name-only of the merge)")
	fs.StringVar(&f.trigger, "trigger", "", "a manual confession's reason (trigger 'manual: <reason>'); with --pr the trigger is 'merge #<pr>'")
	fs.StringVar(&f.ops, "ops", "", "file: the restructure, a JSON list of ops (update, reparent, reorder, add, retire)")
	fs.StringVar(&f.noRestructure, "no-restructure", "", "why a deviated confession changes nothing")
	fs.Var(&f.notes, "note", "a deviation the planner states (a ruling, a measurement); repeatable")
	fs.BoolVar(&f.jsonOut, "j", false, "print the confession as JSON")
	fs.SetOutput(new(strings.Builder))
	return fs
}

// PRForm is the gh-cache child form of PR n.
func (a *App) PRForm(n int) string {
	_, name, _ := strings.Cut(a.Repo, "/")
	return fmt.Sprintf("@ebac-gh-cache-%s-pr-%d", strings.ToLower(name), n)
}

// rootOf walks issue n's parents to its stack's issue 0 (k 0, or no parent).
func (a *App) rootOf(ctx context.Context, n int) (int, error) {
	seen := map[int]bool{}
	for {
		if seen[n] {
			return 0, fmt.Errorf("issue #%d: parent cycle", n)
		}
		seen[n] = true
		is, _, err := a.loadIssue(ctx, n)
		if err != nil {
			return 0, fmt.Errorf("issue #%d: %w", n, err)
		}
		if is.K == 0 || is.Parent == 0 {
			return n, nil
		}
		n = is.Parent
	}
}

// loadTree reads the stack under root (root and every descendant by the children lists).
func (a *App) loadTree(ctx context.Context, root int) (map[int]praxis.Issue, error) {
	tree := map[int]praxis.Issue{}
	queue := []int{root}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if _, done := tree[n]; done || n == 0 {
			continue
		}
		is, _, err := a.loadIssue(ctx, n)
		if err != nil {
			return nil, fmt.Errorf("issue #%d: %w", n, err)
		}
		tree[n] = is
		for _, c := range is.Children {
			queue = append(queue, c.Number)
		}
	}
	return tree, nil
}

// confessions reads praxis.confessions on a form.
func confessions(m map[string]any) ([]praxis.Confession, error) {
	v, ok := lookup(m, "praxis.confessions")
	if !ok {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var cs []praxis.Confession
	if err := json.Unmarshal(b, &cs); err != nil {
		return nil, fmt.Errorf("praxis.confessions: %w", err)
	}
	return cs, nil
}

func (a *App) cmdConfess(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: praxis issue confess <n> (--pr N --changed-from FILE | --trigger TEXT) [--ops FILE] [--no-restructure TEXT] [--note TEXT ...] [-j]")
	}
	if isHelpArg(args[0]) {
		return flag.ErrHelp
	}
	n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return err
	}
	var f confessFlags
	if err := confessFlagSet(&f).Parse(args[1:]); err != nil {
		return err
	}
	if (f.pr == 0) == (f.trigger == "") {
		return errors.New("confess needs exactly one of --pr (a merge) or --trigger (a manual confession)")
	}
	if f.pr != 0 && f.changedFrom == "" {
		return errors.New("confess --pr needs --changed-from FILE (the merge's changed paths)")
	}
	is, _, err := a.loadIssue(ctx, n)
	if err != nil {
		return fmt.Errorf("issue #%d: %w", n, err)
	}
	root, err := a.rootOf(ctx, n)
	if err != nil {
		return err
	}
	tree, err := a.loadTree(ctx, root)
	if err != nil {
		return err
	}
	c := praxis.Confession{ID: a.NewID(), At: a.Now().UTC().Format(time.RFC3339), By: a.By, Issue: n}
	if f.pr != 0 {
		c.Trigger = fmt.Sprintf("merge #%d", f.pr)
		raw, err := os.ReadFile(f.changedFrom)
		if err != nil {
			return err
		}
		pm, err := a.Forms.Get(ctx, a.PRForm(f.pr))
		if err != nil {
			return fmt.Errorf("PR #%d: %w", f.pr, err)
		}
		body, _ := lookup(pm, "gh.body.text")
		c.Deviations = praxis.Deviations(is, strings.Split(string(raw), "\n"), fmt.Sprint(nz(body)), openThreads(pm))
		// the cache trims a large PR's form (threads, body): silence there is not "no deviation"
		if cut, _ := lookup(pm, "gh.body.cut"); cut == true {
			c.Deviations = append(c.Deviations, praxis.Deviation{Kind: praxis.DevNote, Note: "the cached PR body was cut: deferred lines may be missing"})
		}
		if tr, ok := lookup(pm, "sync.trimmed"); ok && tr != nil {
			c.Deviations = append(c.Deviations, praxis.Deviation{Kind: praxis.DevNote, Note: "the cached PR form was trimmed: open threads may be missing"})
		}
	} else {
		c.Trigger = "manual: " + f.trigger
	}
	for _, note := range f.notes {
		c.Deviations = append(c.Deviations, praxis.Deviation{Kind: praxis.DevNote, Note: note})
	}
	if f.ops != "" {
		b, err := os.ReadFile(f.ops)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &c.Ops); err != nil {
			return fmt.Errorf("%s: %w", f.ops, err)
		}
	}
	c.NoRestructure = f.noRestructure
	c.Verdict = praxis.VerdictOf(c.Deviations)
	if len(c.Ops) > 0 { // a restructure is the confession, even when no measured deviation names it
		c.Verdict = praxis.Deviated
	}
	if err := praxis.ValidateConfession(c, tree); err != nil {
		return err
	}
	rm, err := a.Forms.Get(ctx, a.IssueForm(root))
	if err != nil {
		return err
	}
	cs, err := confessions(rm)
	if err != nil {
		return err
	}
	cs = append(cs, c)
	if len(cs) > praxis.MaxConfessions {
		cs = cs[len(cs)-praxis.MaxConfessions:]
	}
	if err := a.Forms.Set(ctx, a.IssueForm(root), "praxis.confessions", cs); err != nil {
		return err
	}
	if f.jsonOut {
		b, _ := json.MarshalIndent(c, "", "  ")
		fmt.Fprintln(a.Out, string(b))
		return nil
	}
	fmt.Fprintf(a.Out, "confession %s on #%d (issue 0 #%d): %s, %d deviations, %d ops; apply: praxis issue repraxis %d --confession %s\n",
		c.ID, n, root, c.Verdict, len(c.Deviations), len(c.Ops), root, c.ID)
	fmt.Fprint(a.Out, praxis.ConfessionComment(c, ""))
	return nil
}

func nz(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// openThreads are the paths of the PR's review threads left unresolved (from its cached form), sorted.
func openThreads(pm map[string]any) []string {
	v, ok := lookup(pm, "gh.threads")
	if !ok {
		return nil
	}
	ts, _ := v.(map[string]any)
	var out []string
	for _, t := range ts {
		tm, _ := t.(map[string]any)
		if r, _ := tm["resolved"].(bool); r {
			continue
		}
		p, _ := tm["path"].(string)
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (a *App) cmdRepraxis(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: praxis issue repraxis <issue 0> --confession ID")
	}
	if isHelpArg(args[0]) {
		return flag.ErrHelp
	}
	root, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
	if err != nil {
		return err
	}
	var id string
	fs := flag.NewFlagSet("repraxis", flag.ContinueOnError)
	fs.StringVar(&id, "confession", "", "the confession id (praxis issue confess printed it)")
	fs.SetOutput(new(strings.Builder))
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if id == "" {
		return errors.New("repraxis needs --confession ID")
	}
	rm, err := a.Forms.Get(ctx, a.IssueForm(root))
	if err != nil {
		return err
	}
	cs, err := confessions(rm)
	if err != nil {
		return err
	}
	x := -1
	for i := range cs {
		if cs[i].ID == id {
			x = i
		}
	}
	if x < 0 {
		return fmt.Errorf("issue #%d holds no confession %s", root, id)
	}
	c := cs[x]
	if c.AppliedAt != "" {
		fmt.Fprintf(a.Out, "confession %s was applied at %s; nothing to do\n", id, c.AppliedAt)
		return nil
	}
	tree, err := a.loadTree(ctx, root)
	if err != nil {
		return err
	}
	if err := praxis.ValidateConfession(c, tree); err != nil { // the tree may have moved since confess
		return err
	}
	a.lastTree = tree
	touched := []int{c.Issue}
	for i, op := range c.Ops {
		n, err := a.applyOp(ctx, c.ID, i, op)
		if err != nil {
			return fmt.Errorf("op %d (%s): %w; ops before it are applied, re-run repraxis to continue", i+1, op.Op, err)
		}
		touched = append(touched, n...)
	}
	seen := map[int]bool{}
	for _, n := range touched {
		if n == 0 || seen[n] {
			continue
		}
		seen[n] = true
		if err := a.Forms.Set(ctx, a.IssueForm(n), "praxis.confessed_by", id); err != nil {
			return err
		}
	}
	if err := a.Forms.Set(ctx, a.IssueForm(root), "want.comments.new.confess-"+id, map[string]any{"body": praxis.ConfessionComment(c, "")}); err != nil {
		return err
	}
	cs[x].AppliedAt = a.Now().UTC().Format(time.RFC3339)
	if err := a.Forms.Set(ctx, a.IssueForm(root), "praxis.confessions", cs); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "confession %s applied on #%d: %d ops, %d issues stamped\n", id, root, len(c.Ops), len(seen))
	return nil
}

// applyOp runs one restructure op through the praxis edges; it returns the issues it touched. An op
// already in effect is a no-op (a re-run after a partial failure skips it).
func (a *App) applyOp(ctx context.Context, cid string, idx int, op praxis.Op) ([]int, error) {
	switch op.Op {
	case praxis.OpUpdate:
		is, _, err := a.loadIssue(ctx, op.Issue)
		if err != nil {
			return nil, err
		}
		g := map[string]any{}
		for k, v := range praxisKeys(is) {
			g[k] = v
		}
		for k, v := range op.Keys {
			g[k] = v
		}
		up, err := praxis.FromForm(map[string]any{"praxis": g})
		if err != nil {
			return nil, err
		}
		up.Number = op.Issue
		ps, err := a.parentState(ctx, up.Parent)
		if err != nil {
			return nil, err
		}
		if err := praxis.ValidateUpdate(up, ps); err != nil {
			return nil, err
		}
		return []int{op.Issue}, a.writePraxis(ctx, a.IssueForm(op.Issue), up)
	case praxis.OpReparent:
		// converge in an order that never orphans the piece: list it under the new parent, point it there,
		// then drop it from the old one; a re-run after a failure redoes the steps that did not land
		is, _, err := a.loadIssue(ctx, op.Issue)
		if err != nil {
			return nil, err
		}
		old := is.Parent
		if err := a.putChild(ctx, op.Parent, praxis.Child{Number: op.Issue, K: is.K, Summary: is.Summary, Status: is.Status}); err != nil {
			return nil, err
		}
		if old != op.Parent {
			is.Parent = op.Parent
			if err := a.writePraxis(ctx, a.IssueForm(op.Issue), is); err != nil {
				return nil, err
			}
		}
		touched := []int{op.Issue, op.Parent}
		for _, p := range a.lastTree {
			if p.Number == op.Parent || p.Number == op.Issue {
				continue
			}
			for _, ch := range p.Children {
				if ch.Number == op.Issue {
					if err := a.dropChild(ctx, p.Number, op.Issue); err != nil {
						return nil, err
					}
					touched = append(touched, p.Number)
				}
			}
		}
		return touched, nil
	case praxis.OpReorder:
		is, _, err := a.loadIssue(ctx, op.Issue)
		if err != nil {
			return nil, err
		}
		if err := a.putChild(ctx, is.Parent, praxis.Child{Number: op.Issue, K: op.K, Summary: is.Summary, Status: is.Status}); err != nil {
			return nil, err
		}
		if is.K != op.K {
			is.K = op.K
			if err := a.writePraxis(ctx, a.IssueForm(op.Issue), is); err != nil {
				return nil, err
			}
		}
		return []int{op.Issue, is.Parent}, nil
	case praxis.OpAdd:
		p, _, err := a.loadIssue(ctx, op.Parent)
		if err != nil {
			return nil, err
		}
		g := map[string]any{}
		for k, v := range op.Keys {
			g[k] = v
		}
		g["topic"], g["parent"], g["k"] = p.Topic, op.Parent, op.K
		if _, ok := g["n"]; !ok {
			g["n"] = p.N
		}
		if _, ok := g["status"]; !ok {
			g["status"] = string(praxis.Claimed)
		}
		if p.Queue != "" {
			g["queue"] = p.Queue
		}
		is, err := praxis.FromForm(map[string]any{"praxis": g})
		if err != nil {
			return nil, err
		}
		ps, err := a.parentState(ctx, op.Parent)
		if err != nil {
			return nil, err
		}
		// the request id is fixed per (confession, op). A re-run first reuses a piece of the stack minted under
		// that id (its form holds praxis.id), so it holds after the sync's 24 h created record is gone; else it
		// asks again with the same id, and within those 24 h the sync answers with the issue it created.
		rid := praxis.OpRequestID(cid, idx)
		num := 0
		for n, t := range a.lastTree {
			if t.ID == rid {
				num = n
			}
		}
		if num == 0 {
			if num, _, err = a.askIssue(ctx, rid, is, ps, "confess"); err != nil {
				return nil, err
			}
		}
		return []int{num, op.Parent}, a.putChild(ctx, op.Parent, praxis.Child{Number: num, K: op.K, Summary: is.Summary, Status: is.Status})
	case praxis.OpRetire:
		is, _, err := a.loadIssue(ctx, op.Issue)
		if err != nil {
			return nil, err
		}
		if is.Status != praxis.Resolved {
			if err := praxis.ValidateEdge(is.Status, praxis.Resolved); err != nil {
				return nil, err
			}
			is.Status, is.Reason = praxis.Resolved, op.Reason
			if err := a.writePraxis(ctx, a.IssueForm(op.Issue), is); err != nil {
				return nil, err
			}
		}
		return []int{op.Issue, is.Parent}, a.putChild(ctx, is.Parent, praxis.Child{Number: op.Issue, K: is.K, Summary: is.Summary, Status: praxis.Resolved})
	}
	return nil, fmt.Errorf("unknown op %q", op.Op)
}

// dropChild removes child n from parent p's children list (absent: nothing).
func (a *App) dropChild(ctx context.Context, p, n int) error {
	if p == 0 {
		return nil
	}
	is, _, err := a.loadIssue(ctx, p)
	if err != nil {
		return err
	}
	kept := is.Children[:0]
	for _, c := range is.Children {
		if c.Number != n {
			kept = append(kept, c)
		}
	}
	is.Children = kept
	return a.writePraxis(ctx, a.IssueForm(p), is)
}

// putChild sets child c in parent p's children list (replaced by number, else appended), sorted by k.
func (a *App) putChild(ctx context.Context, p int, c praxis.Child) error {
	if p == 0 {
		return nil
	}
	is, _, err := a.loadIssue(ctx, p)
	if err != nil {
		return err
	}
	found := false
	for i := range is.Children {
		if is.Children[i].Number == c.Number {
			is.Children[i].K, is.Children[i].Summary, is.Children[i].Status = c.K, c.Summary, c.Status
			found = true
		}
	}
	if !found {
		is.Children = append(is.Children, c)
	}
	sort.SliceStable(is.Children, func(i, j int) bool { return is.Children[i].K < is.Children[j].K })
	return a.writePraxis(ctx, a.IssueForm(p), is)
}
