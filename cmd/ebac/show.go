package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/fleet"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/sdk/brief"
	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/trigger"
)

// ---------- ls / show ----------

func cmdLs(ctx context.Context, g globals, args []string) error {
	fs := newFlagSet("ls")
	asJSON := fs.Bool("j", false, "JSON")
	live := fs.Bool("live", false, "read every critic form now (one figaro list + one read per form) instead of ebacd's roster")
	_ = fs.Parse(args)
	// #102: ebacd's roster, over its endpoint, rebuilt after each of its
	// listings (every minute) and shown with its age: one ls listed figaro
	// and read every ebac form twice (10-20 CPU-s of figarod, 12-01). --live
	// reads the forms, as ls always did since the planner's 11-19 ruling
	// (the published index lagged a set); ebacd down is an error naming it,
	// never a silent fallback.
	var rows []fleet.RosterRow
	var sum fleet.RosterSummary
	var age time.Duration
	source := "live"
	if *live {
		st, err := form.NewStore(figaro.NewFigaro(g.figaro))
		if err != nil {
			return err
		}
		if rows, sum, err = fleet.BuildRoster(ctx, st, st.Fig, ""); err != nil {
			return err
		}
	} else {
		root, err := form.StateRoot()
		if err != nil {
			return err
		}
		rep, err := fleet.AskRoster(ctx, fleet.RosterSock(root))
		if err != nil {
			return fmt.Errorf("ebac ls: %w", err)
		}
		rows, sum, source = rep.Critics, rep.Summary, "ebacd"
		age = max(0, time.Since(rep.BuiltAt))
	}

	if *asJSON {
		fleet.DumpJSON(map[string]any{"source": source, "age_seconds": int(age.Seconds()), "summary": sum, "critics": rows})
		return nil
	}
	if len(rows) == 0 {
		fmt.Println("no active critics (ebac add --name ...)")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CRITIC\tMODE\tSEAT\tPRS\tOPEN\tUNRES\tROUND\tEVERY\tEND\tHEALTH")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\t%s\t%s\n",
			r.Critic, r.Mode, r.Seat, r.PRs, r.Open, r.Unresolved, r.Round, r.Every, r.End, r.Health)
	}
	tw.Flush()
	fmt.Printf("\n%d critic(s), %d PRs (%d open), %d unresolved threads, %d awaiting a reply\n",
		sum.Critics, sum.PRs, sum.OpenPRs, sum.Unresolved, sum.Awaiting)
	switch {
	case source == "live":
		fmt.Println("source: live (every critic form read now)")
	case age > rosterStale:
		// ebacd rebuilds it every minute: past this, its listing has stopped.
		fmt.Printf("source: ebacd, STALE by %s: is ebacd listing? (ebac ls --live reads the forms)\n", age.Round(time.Second))
	default:
		fmt.Printf("source: ebacd, %s old (ebac ls --live reads the forms)\n", age.Round(time.Second))
	}
	if sum.Unhealthy > 0 {
		fmt.Printf("%d unhealthy — ebac show --critic N\n", sum.Unhealthy)
	}
	return nil
}

// rosterStale: ebacd rebuilds its roster every sched.DefaultListEvery (1
// min); three missed rebuilds say its listing has stopped.
const rosterStale = 3 * time.Minute

func cmdShow(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("show", flag.ExitOnError)
	name := fs.String("critic", "", "critic name")
	asJSON := fs.Bool("j", false, "JSON")
	live := fs.Bool("live", false, "find the critic's form by listing figaro instead of asking ebacd")
	_ = fs.Parse(args)
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	f, err := showForm(ctx, st, *name, *live)
	if err != nil {
		return err
	}
	// One read of the critic's form gives both the critic and its snapshot
	// (#102: two FindCritic calls each listed figaro and read every form).
	w, err := f.Critic()
	if err != nil {
		return err
	}
	snap, _ := f.Snapshot()
	if *asJSON {
		fleet.DumpJSON(map[string]any{"critic": w, "snapshot": snap})
		return nil
	}
	fig := st.Fig
	seat := "(empty)"
	// The seat from the form just read when it is the alert target (no second read).
	if t, ok, err := fleet.SeatOf(ctx, fleet.CensusSeats{C: &form.Census{Forms: []*form.CriticForm{f}}, Fig: fig}, w); err == nil && t != "" {
		seat = t
		if !ok {
			seat += " (unreachable)"
		}
	}
	// AwaitingUs("") is not "unknown me", it is "every non-empty author
	// counts as not-me" (strings.EqualFold(x, "") is false for any
	// non-empty x) -- so an unresolved thread and an awaiting-a-reply
	// thread became the same column here even though poll.go resolves a
	// real identity before ever computing the same Counts. Same mistake
	// that mattered enough to fix in poll.go; this is the one display
	// path that never got it. Best-effort: a Whoami failure degrades to
	// the old (wrong-but-not-crashing) behavior rather than erroring the
	// whole command.
	fmt.Printf("critic     %s (%s)\n", w.Name, w.Mode)
	if a := w.AlertTarget(); a != w.FormID {
		fmt.Printf("role      %s, alert %s -> %s\n", w.FormID, a, seat)
	} else {
		fmt.Printf("role      %s -> %s\n", w.FormID, seat)
	}
	fmt.Printf("schedule  ebacd, every %s, last polled %s\n", w.Interval(), stamp(w.Runtime.LastPolled))
	fmt.Printf("round     %d, last success %s\n", w.Runtime.Round, stamp(w.Runtime.LastSuccess))
	// The scheduler's own next due, from ebacd's endpoint (no figaro list or
	// second form read, #156), best effort: a failure is printed, never fatal.
	if e, err := fleet.AskEntry(ctx, fleet.RosterSock(st.Root), w.Name); err != nil {
		fmt.Printf("next due  unknown: %v\n", err)
	} else {
		fmt.Printf("next due  %s\n", fleet.NextDue(e, time.Now()))
	}
	fmt.Printf("stop when %s\n", brief.DescribeStop(w.Stop))
	if w.Runtime.LastError != "" {
		fmt.Printf("error     %s\n", w.Runtime.LastError)
	}
	fmt.Printf("trigger   %s\n", describeTrigger(w))
	if w.PingEverySec > 0 {
		fmt.Printf("collect   %s\n", describeCollect(w))
	}
	if n := len(w.Runtime.PendingEvents); n > 0 {
		fmt.Printf("pending   %d undelivered event(s), retry %d, next %s\n",
			n, w.Runtime.RetryCount, stamp(w.Runtime.NextRetryAt))
	}
	if a := w.Author; a != nil {
		fmt.Printf("author    %s in %s since %s, alert %s\n", a.Login, strings.Join(a.Repos, ","), a.Since.UTC().Format(time.RFC3339), w.AlertTarget())
		if s := w.Runtime.Author; s != nil {
			fmt.Printf("seen      %d PR(s)\n", len(s.Seen))
		}
		return nil
	}
	if k := w.Keel; k != nil {
		fmt.Printf("keel      %s paths %s, waiting on %s, self %s, alert %s\n", k.Repo, strings.Join(k.Paths, ","),
			strings.Join(k.WaitingOn, ","), strings.Join(k.Self, ","), w.AlertTarget())
		for _, l := range keelStateLines(w, keelFormThreads(f)) {
			fmt.Println(l)
		}
		return nil
	}
	if r := w.Releases; r != nil {
		fmt.Printf("releases  %s, alert %s\n", r.Repo, w.AlertTarget())
		if s := w.Runtime.Releases; s != nil {
			fmt.Printf("seen      %d tag(s)%s\n", len(s.Seen), map[bool]string{true: ", conditional (ETag cached: a 304 costs no quota)", false: ""}[s.ETag != ""])
			fmt.Printf("limit     %s\n", describeLimit(s, time.Now()))
		}
		return nil
	}
	if b := w.Band; b != nil {
		fmt.Printf("band-hub  socket %s, utility %s, repo %s\n", b.Socket, strings.Join(b.Utility, ","), b.Repo)
		return nil
	}
	if w.Chat != nil {
		fmt.Printf("chat      %s (%s)\n", w.Chat.Topic, w.Chat.ID)
		if t := w.Runtime.Teams; t != nil {
			fmt.Printf("seen      %d message(s), gone streak %d\n", len(t.Seen), t.GoneStreak)
		}
		return nil
	}
	me, _ := forge.NewGH(g.gh, w.Host).Whoami(ctx)
	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PR\tSTATE\tHEAD\tTHREADS\tUNRES\tAWAITING\tTITLE")
	for _, row := range prTableRows(w.PRs, snap, me) {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
			row.Key, row.State, row.Head, row.Threads, row.Unresolved, row.Awaiting, model.FirstLine(row.Title))
	}
	tw.Flush()
	return nil
}

func keelStateLines(w *model.Critic, threadsOnForm int) []string {
	var out []string
	if err := keelcfg.CheckNames(w.Keel); err != nil {
		out = append(out, fmt.Sprintf("names     %v", err))
	}
	s := w.Runtime.Keel
	switch {
	case s == nil:
	case w.Keel.Feed && !s.FeedStarted:
		out = append(out, "feed      not started: the first round reads the threads and records them")
	case w.Keel.Feed:
		out = append(out, fmt.Sprintf("feed      cursor %d, gone streak %d", s.Cursor, s.GoneStreak),
			fmt.Sprintf("threads   %d on the form (key threads); feed events carry the comments, so no seen count is kept", threadsOnForm))
	default:
		out = append(out, fmt.Sprintf("seen      %d comment(s) in %d thread(s), gone streak %d", len(s.Seen), len(s.Resolved), s.GoneStreak))
	}
	return out
}

func keelFormThreads(f *form.CriticForm) int {
	var threads map[string]json.RawMessage
	_ = json.Unmarshal(f.Keys["threads"], &threads)
	return len(threads)
}

// showForm is critic name's form, read now. ebacd's roster names the form
// (one endpoint request, then ONE figaro read); --live finds it by listing
// figaro. A form the roster names that no longer carries the critic is an
// error naming --live, never a silent second lookup.
func showForm(ctx context.Context, st *form.Store, name string, live bool) (*form.CriticForm, error) {
	if live {
		st.Locate = nil // --live lists figaro, never the roster (#156b review B1)
		return st.FindCritic(ctx, name)
	}
	id, err := fleet.AskForm(ctx, fleet.RosterSock(st.Root), name)
	if err != nil {
		return nil, fmt.Errorf("ebac show: %w (ebac show --live --critic %s lists figaro instead)", err, name)
	}
	f, err := st.ReadForm(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("ebac show: ebacd names %s for critic %s: %w (ebac show --live --critic %s)", id, name, err, name)
	}
	if w, err := f.Critic(); err == nil && w.Name != name {
		return nil, fmt.Errorf("ebac show: ebacd's roster names %s for critic %s, which now carries %s (ebac show --live --critic %s)", id, name, w.Name, name)
	}
	return f, nil
}

// prTableRow is one line of `ebac show`'s PR table. Split out from cmdShow
// so the AWAITING-vs-UNRES computation is testable without a live GH call.
type prTableRow struct {
	Key                           string
	State, Head, Title            string
	Threads, Unresolved, Awaiting int
}

func prTableRows(refs []model.PRRef, snap *model.Snapshot, me string) []prTableRow {
	rows := make([]prTableRow, 0, len(refs))
	for _, r := range refs {
		row := prTableRow{Key: string(r.Key()), State: "?", Head: "-", Title: r.Title}
		if snap != nil {
			if p, ok := snap.PRs[r.Key()]; ok {
				c := p.Counts(me)
				row.State, row.Head, row.Title = p.State, model.Short(p.HeadSHA), p.Title
				row.Threads, row.Unresolved, row.Awaiting = c.Threads, c.Unresolved, c.AwaitingUs
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format(time.RFC3339)
}

// describeTrigger is the rule set in force, compact, and why it is not the
// form's own value when it is not.
func describeTrigger(w *model.Critic) string {
	rules, errText := poll.Rules(w)
	from := "form key " + trigger.FormKey
	if len(w.Trigger) == 0 {
		from = "source default (no " + trigger.FormKey + " key)"
	}
	out := fmt.Sprintf("%s: %s", from, rules.JSON())
	if errText != "" {
		out += "\n          ERROR " + errText
	}
	return out
}

// describeLimit is a release watch's GitHub rate-limit state: unauthenticated
// api.github.com allows 60 requests an hour per IP, and the host's IP is shared.
func describeLimit(s *model.ReleasesState, now time.Time) string {
	if now.Before(s.LimitedUntil) {
		return fmt.Sprintf("RATE LIMITED by GitHub until %s (back-off, not a failure; no request before it)", s.LimitedUntil.UTC().Format(time.RFC3339))
	}
	if s.Remaining != nil {
		return fmt.Sprintf("%d request(s) left this hour (unauthenticated, shared egress IP)", *s.Remaining)
	}
	return "not limited"
}
