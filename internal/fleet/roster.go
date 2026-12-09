package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gluck/ebac/internal/figaro"
	"github.com/gluck/ebac/internal/form"
	"github.com/gluck/ebac/internal/sched"
	"github.com/gluck/ebac/sdk/brief"
	"github.com/gluck/ebac/sdk/model"
)

// The roster is a special role: one form holding a view of every active PR
// review. Cast an overseer into it and that aria sees the whole fleet change
// under it without subscribing to each critic.
//
// It is rebuilt WHOLESALE from the state directory by one writer, never
// patched by each critic. Concurrent pollers appending their own row to a
// shared form is a lost-update bug waiting for a busy afternoon.

type RosterRow struct {
	Critic     string `json:"critic"`
	Form       string `json:"form"`
	Seat       string `json:"seat"`
	Mode       string `json:"mode"`
	PRs        int    `json:"prs"`
	Open       int    `json:"open"`
	Unresolved int    `json:"unresolved"`
	Awaiting   int    `json:"awaiting_reply"`
	Round      int    `json:"round"`
	LastPolled string `json:"last_polled,omitempty"`
	Every      string `json:"every"` // the interval ebacd polls it at
	End        string `json:"end"`   // every end it has, or its purge date once archived
	Health     string `json:"health"`
	Pending    int    `json:"pending_delivery,omitempty"`
}

type RosterSummary struct {
	Critics     int    `json:"critics"`
	Archived    int    `json:"archived,omitempty"` // archived critics still listed: each goes at its purge date
	PRs         int    `json:"prs"`
	OpenPRs     int    `json:"open_prs"`
	Unresolved  int    `json:"unresolved_threads"`
	Awaiting    int    `json:"awaiting_reply"`
	Unhealthy   int    `json:"unhealthy"`
	SeatsEmpty  int    `json:"seats_empty"`
	GeneratedAt string `json:"generated_at"`
}

// rosterFormName is the roster's form name: FindForms reads only forms so named.
const rosterFormName = "ebac-roster"

// RosterForm finds the roster (FindForms: named ebac-roster, kind
// ebac.roster), minting it on first use. Like the queue, it is found in
// figaro, never through a pointer on disk.
func RosterForm(ctx context.Context, fig *figaro.Figaro) (string, error) {
	found, err := FindForms(ctx, fig, rosterFormName, "ebac.roster")
	if err != nil {
		return "", err
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		id, err := fig.FormNew(ctx, rosterFormName)
		if err != nil {
			return "", err
		}
		if err := fig.SetJSON(ctx, id, "kind", "ebac.roster"); err != nil {
			return "", err
		}
		return id, nil
	}
	return "", fmt.Errorf("%d forms claim kind ebac.roster (%s): remove the stale ones", len(found), strings.Join(found, ", "))
}

// BuildRoster is the roster from ONE census (#102): one figaro list and one
// read per ebac form that is not a critic's child; snapshots, the heartbeat
// and role forms' holders come from that census, never from another read.
func BuildRoster(ctx context.Context, st *form.Store, fig *figaro.Figaro, me string) ([]RosterRow, RosterSummary, error) {
	c, err := st.Census(ctx)
	if err != nil {
		return nil, RosterSummary{}, err
	}
	beat, beatErr := BeatOf(c) // nil, nil: no heartbeat form; an error: it could not be read
	rows, sum := RosterOf(ctx, st.CriticsOf(c), form.BrokenOf(c), c, CensusSeats{C: c, Fig: fig}, beat, beatErr, me, time.Now())
	return rows, sum, nil
}

// RosterOf is the roster of the critics and broken critic forms of census c,
// judged at now against beat. ebacd builds it after every listing of its own
// (sched.Scheduler.List) and serves it to ebac ls (RosterServer).
func RosterOf(ctx context.Context, critics []*model.Critic, broken []form.Broken, c *form.Census, seats seatReader, beat *sched.Beat, beatErr error, me string, now time.Time) ([]RosterRow, RosterSummary) {
	var rows []RosterRow
	var sum RosterSummary
	for _, w := range critics {
		if w.Runtime.Archived {
			// Shown until its purge: nothing lives indefinitely, and the date says when it goes.
			rows = append(rows, RosterRow{Critic: w.Name, Form: w.FormID, Mode: modeLabel(w), Round: w.Runtime.Round,
				Every: "-", End: w.EndLabel(), Health: "archived: " + model.FirstLine(w.Runtime.StopReason)})
			sum.Archived++
			continue
		}
		row := RosterRow{
			Critic: w.Name, Form: w.FormID, Mode: modeLabel(w),
			PRs: len(w.PRs), Round: w.Runtime.Round,
			Pending: len(w.Runtime.PendingEvents),
		}
		if !w.Runtime.LastPolled.IsZero() {
			row.LastPolled = w.Runtime.LastPolled.UTC().Format(time.RFC3339)
		}
		row.Every = w.Interval().String()
		row.End = w.EndLabel()

		// Seat health is asked the one way everything else asks it. Two instruments that disagree about one fact are worse
		// than one instrument: the roster used to score an unreachable seat
		// as "ok" because it only tested for emptiness.
		seat, seatOK, _ := SeatOf(ctx, seats, w)
		row.Seat = seat
		if row.Seat == "" {
			row.Seat = "(empty)"
			sum.SeatsEmpty++
		} else if !seatOK {
			row.Seat += " (unreachable)"
			sum.SeatsEmpty++
		}
		if f := c.Form(w.FormID); f != nil {
			if snap, _ := f.Snapshot(); snap != nil {
				for _, pr := range snap.PRs {
					if !pr.Closed() {
						row.Open++
					}
					n := pr.Counts(me)
					row.Unresolved += n.Unresolved
					row.Awaiting += n.AwaitingUs
				}
			}
		}
		row.Health = health(w, row, now, beat, beatErr)
		if row.Health != "ok" {
			sum.Unhealthy++
		}
		sum.PRs += row.PRs
		sum.OpenPRs += row.Open
		sum.Unresolved += row.Unresolved
		sum.Awaiting += row.Awaiting
		rows = append(rows, row)
	}
	// A form whose critic key is unusable cannot be listed by name: it is an
	// ERROR row, never a silent drop (2026-11-10: four wiped critics vanished).
	for _, b := range broken {
		rows = append(rows, RosterRow{Critic: b.Critic(), Form: b.FormID, Mode: "?", Seat: b.Holder, Health: BrokenHealth(b)})
		sum.Unhealthy++
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Critic < rows[j].Critic })
	sum.Critics = len(rows) - sum.Archived // live (and broken) critics; archived ones are listed until purged
	sum.GeneratedAt = now.UTC().Format(time.RFC3339)
	return rows, sum
}

// CensusSeats answers SeatOf from a census: a form the census read gives its
// target-aria, a role form figaro listed gives the row's target_aria, an aria
// figaro listed (not reaped, not expired) exists. Only what the census does
// not hold goes to figaro, one call each, as SeatOf always asked.
type CensusSeats struct {
	C   *form.Census
	Fig seatReader
}

func (s CensusSeats) Form(ctx context.Context, id string) (map[string]any, error) {
	if f := s.C.Form(id); f != nil {
		var t string
		_ = json.Unmarshal(f.Keys["target-aria"], &t)
		return map[string]any{"target-aria": t}, nil
	}
	if r, ok := s.C.Row(id); ok && r.Kind == "form" {
		return map[string]any{"target-aria": r.TargetAria}, nil
	}
	return s.Fig.Form(ctx, id)
}

func (s CensusSeats) AriaExists(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	if r, ok := s.C.Row(id); ok && r.Kind != "form" && r.ReapedAt == 0 && (r.ExpiresAt == 0 || r.ExpiresAt > time.Now().UnixMilli()) {
		return true
	}
	return s.Fig.AriaExists(ctx, id)
}

// BrokenHealth is a broken critic form's health column.
func BrokenHealth(b form.Broken) string {
	return "ERROR critic key unusable (" + b.Err + "); see the form's " + model.CriticErrorKey
}

// seatReader is what SeatOf needs from figaro (a fake in tests).
type seatReader interface {
	Form(ctx context.Context, id string) (map[string]any, error)
	AriaExists(ctx context.Context, id string) bool
}

// SeatOf is the aria a critic's deliveries reach: the holder (target-aria) of
// its ALERT target, which is its own role form unless it was added with
// --alert @ROLE. An --alert critic has no seat of its own by design; it is
// seated when the alert role resolves to a live aria. ok says that aria
// exists; err is a form that could not be read.
func SeatOf(ctx context.Context, fig seatReader, w *model.Critic) (seat string, ok bool, err error) {
	form, err := fig.Form(ctx, w.AlertTarget())
	if err != nil {
		return "", false, err
	}
	if t, _ := form["target-aria"].(string); t != "" {
		return t, fig.AriaExists(ctx, t), nil
	}
	return "", false, nil
}

func health(w *model.Critic, row RosterRow, now time.Time, beat *sched.Beat, beatErr error) string {
	switch {
	case w.Runtime.Stopped:
		return "stopped: " + w.Runtime.StopReason
	case row.Seat == "(empty)" && w.NeedsSeat():
		return "no seat cast"
	case strings.HasSuffix(row.Seat, "(unreachable)"):
		return "seat aria is gone; re-cast"
	case w.NoAuthority:
		return model.NoAuthorityNote(w.FormID)
	case len(w.FormIgnored) > 0:
		return model.IgnoredNote(w.FormIgnored)
	case beatErr != nil:
		return "heartbeat unreadable: " + model.FirstLine(beatErr.Error())
	case beat == nil:
		return "no ebacd heartbeat (is ebacd running?)"
	case beatStale(beat, now) > 0:
		return fmt.Sprintf("ebacd heartbeat %s old: scheduler down", now.Sub(beat.At).Round(time.Second))
	case w.StateRefused != "":
		return "state write refused (no new child minted, fail closed) " + w.StateRefused
	case lateBy(w, beat, now) > 0:
		return fmt.Sprintf("late: last round %s ago, polls every %s", now.Sub(beat.Critics[w.Name].Last).Round(time.Second), w.Interval())
	case w.Runtime.ConsecutiveFailures > 0:
		return fmt.Sprintf("%d consecutive failures", w.Runtime.ConsecutiveFailures)
	case len(w.Runtime.PendingEvents) > 0 && w.Runtime.RetryCount > 0:
		return fmt.Sprintf("delivery retrying (%d)", w.Runtime.RetryCount)
	case w.Runtime.LastError != "":
		return "error: " + model.FirstLine(w.Runtime.LastError)
	}
	if w.Undeclared {
		// Last: a failing critic shows its failure, not only that it is undeclared (review 7d507c69 A2).
		return model.UndeclaredNote
	}
	return "ok"
}

func SyncRoster(ctx context.Context, st *form.Store, fig *figaro.Figaro, me string) (string, RosterSummary, error) {
	id, err := RosterForm(ctx, fig)
	if err != nil {
		return "", RosterSummary{}, err
	}
	figaro.Renew(ctx, fig, id)
	rows, sum, err := BuildRoster(ctx, st, fig, me)
	if err != nil {
		return "", RosterSummary{}, err
	}
	// Top-level keys, whole values. Same rule as everywhere else.
	if err := fig.SetJSON(ctx, id, "kind", "ebac.roster"); err != nil {
		return "", sum, err
	}
	if err := fig.SetJSON(ctx, id, "summary", sum); err != nil {
		return "", sum, err
	}
	if err := fig.SetJSON(ctx, id, "critics", rows); err != nil {
		return "", sum, err
	}
	if err := fig.SetJSON(ctx, id, "harness", map[string]string{
		"refresh":   "ebac roster --sync",
		"detail":    "ebac show --critic <name>",
		"read_only": "This is a VIEW. Do not act on the pull requests it names.",
	}); err != nil {
		return "", sum, err
	}
	return id, sum, nil
}

func DumpJSON(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

// ReadRoster returns the published index without interrogating a single
// critic: one form read instead of N figaro round-trips plus N snapshot
// loads. The reconciler is its only writer.
//
// It returns the index's OWN age. A stale index and a fresh one are otherwise
// identical on screen, and an operator reading two-day-old health as current
// is worse served than one told the index is cold — which is exactly how the
// roster misreported 0 PRs on a 4-PR fleet for two days.
func ReadRoster(ctx context.Context, st *form.Store, fig *figaro.Figaro) (rows []RosterRow, sum RosterSummary, age time.Duration, err error) {
	found, err := FindForms(ctx, fig, rosterFormName, "ebac.roster")
	if err != nil {
		return nil, sum, 0, err
	}
	if len(found) != 1 {
		return nil, sum, 0, fmt.Errorf("%d roster forms: run `ebac reconcile`", len(found))
	}
	id := found[0]
	form, err := fig.Form(ctx, id)
	if err != nil {
		return nil, sum, 0, fmt.Errorf("roster form %s unreadable: %w", id, err)
	}
	if _, ok := form["critics"]; !ok {
		return nil, sum, 0, fmt.Errorf("roster form %s not yet published: run `ebac reconcile`", id)
	}
	raw, err := json.Marshal(form["critics"])
	if err != nil {
		return nil, sum, 0, err
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		// A truncated roster is a cut object, so this is where elision
		// surfaces. Say which failure it was rather than reporting an
		// empty fleet.
		return nil, sum, 0, fmt.Errorf("roster index unparseable (elided at %d chars?): %w", brief.FormValueElisionLimit, err)
	}
	rawSum, err := json.Marshal(form["summary"])
	if err == nil {
		_ = json.Unmarshal(rawSum, &sum)
	}
	if sum.GeneratedAt != "" {
		if t, e := time.Parse(time.RFC3339, sum.GeneratedAt); e == nil {
			age = time.Since(t)
		}
	}
	return rows, sum, age, nil
}

// modeLabel renders the mode with a "+w" suffix when the critic may act on its
// own PRs, so `ebac ls` shows the grant at a glance rather than hiding it one
// `ebac show` away. A capability nobody can see is a capability nobody audits.
func modeLabel(w *model.Critic) string {
	s := string(w.Mode)
	if w.Write {
		s += "+w"
	}
	if w.Approve {
		s += "+a"
	}
	return s
}

// LateFactor: a live critic whose last round (as ebacd's heartbeat records
// it) is older than this many intervals is late: ebacd defers it, or its
// rounds do not end. The critic's own last_polled is NOT the instrument: a
// quiet round persists nothing, so it lags by hours on a healthy critic.
const LateFactor = 4

// lateBy is how far past LateFactor intervals a live critic's last round is
// (0: on time, not yet run by this ebacd, stopped or archived).
func lateBy(w *model.Critic, beat *sched.Beat, now time.Time) time.Duration {
	e, ok := beat.Critics[w.Name]
	if w.Runtime.Stopped || w.Runtime.Archived || !ok || e.Last.IsZero() {
		return 0
	}
	return max(0, now.Sub(e.Last)-LateFactor*w.Interval())
}

// beatStale is how far past twice its own period the heartbeat is (0: fresh).
func beatStale(b *sched.Beat, now time.Time) time.Duration {
	every := time.Duration(b.EveryS) * time.Second
	if every <= 0 {
		every = sched.BeatEvery
	}
	return max(0, now.Sub(b.At)-2*every)
}

// BeatOf is ebacd's heartbeat from a census (the one ebac form of kind
// sched.BeatKind, minted ebac-ebacd): nil, nil when there is no such form; an
// error when it cannot be read (two such forms, or a form without a beat),
// never folded into "missing".
func BeatOf(c *form.Census) (*sched.Beat, error) {
	var found []string
	for _, f := range c.OfKind(sched.BeatKind) {
		found = append(found, f.ID)
	}
	return beatFrom(found, func(id string) (map[string]any, error) {
		f := c.Form(id)
		m := map[string]any{}
		for k, v := range f.Keys {
			var x any
			_ = json.Unmarshal(v, &x)
			m[k] = x
		}
		return m, nil
	})
}

// BeatName is the name of ebacd's heartbeat form (writeBeat mints it).
const BeatName = "ebac-ebacd"

// NextDue is the line ebac show prints for a critic's place in ebacd's live
// schedule (the entry ebacd's door answers with the critic's form): its next
// round (and a pending wake), or why it has none.
func NextDue(e *sched.Entry, now time.Time) string {
	if e == nil {
		return "not in ebacd's schedule (stopped, archived, without authority, or not yet listed)"
	}
	var parts []string
	switch {
	case e.Running && e.Hung:
		parts = append(parts, "round HUNG past its deadline")
	case e.Running:
		parts = append(parts, "round running")
	case !e.Next.After(now):
		parts = append(parts, fmt.Sprintf("DUE since %s (%s ago)", e.Next.UTC().Format(time.RFC3339), now.Sub(e.Next).Round(time.Second)))
	default:
		parts = append(parts, fmt.Sprintf("%s (in %s)", e.Next.UTC().Format(time.RFC3339), e.Next.Sub(now).Round(time.Second)))
	}
	if !e.WakeAt.IsZero() {
		parts = append(parts, "wake "+e.WakeAt.UTC().Format(time.RFC3339))
	}
	if e.Deferred != "" {
		parts = append(parts, "deferred: "+e.Deferred)
	}
	if e.Err != "" {
		parts = append(parts, "last round error: "+e.Err)
	}
	return strings.Join(parts, "; ")
}

// beatFrom decodes the heartbeat from the forms of its kind.
func beatFrom(found []string, read func(id string) (map[string]any, error)) (*sched.Beat, error) {
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("%d heartbeat forms (%s)", len(found), strings.Join(found, ", "))
	}
	f, err := read(found[0])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", found[0], err)
	}
	raw, err := json.Marshal(f["beat"])
	if err != nil {
		return nil, err
	}
	var b sched.Beat
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("%s: beat: %w", found[0], err)
	}
	if b.At.IsZero() {
		return nil, fmt.Errorf("%s has no beat", found[0])
	}
	return &b, nil
}
