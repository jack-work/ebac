// Package plugin is the one protocol between the ebac core and its source
// plugins: separate executables (ebac-gh, ebac-keel, ebac-tomb, ...) that
// translate one upstream each.
//
// One exec per operation: the core writes ONE JSON Request on the plugin's
// stdin and reads ONE JSON Reply from its stdout; the plugin's stderr goes to
// the core's stderr (the journal). A plugin that exits non-zero, times out,
// writes more than MaxReply bytes, or writes anything that is not a Reply of
// this Version fails the round with that error; it never crashes the core.
//
// Division of labour. A plugin reads and writes its upstream and nothing
// else: it fetches, diffs, and returns events, inbox items, form keys, gone
// markers and its own state. The core owns everything figaro: the role form
// (one Commit per round), the trigger rules, pending events, delivery, the
// lease, archival and timers. Plugins run as the core's uid, so
// the boundary is the sandbox (Sandbox): each plugin execs under bubblewrap
// with the angelus socket's directory hidden from its mount namespace.
package plugin

import (
	"encoding/json"

	"github.com/jack-work/ebac/sdk/model"
)

// Version is the protocol's MAJOR revision; a reply of any other major is
// refused, naming both. Minor is additive: a core runs plugins of its own minor
// or lower.
const (
	Version = 1
	Minor   = 2
)

// MaxReply caps a plugin's stdout. A reply this large is a bug, not news.
const MaxReply = 8 << 20

type Op string

const (
	// OpHello is the handshake: Serve answers it from the plugin's Info
	// (name, sources, protocol) without calling the handler.
	OpHello Op = "hello"
	// OpRound fetches the upstream once and returns what changed.
	OpRound Op = "round"
	// OpPost takes posts the core has already AUTHORIZED as far as they go
	// upstream and returns them with their receipt fields set.
	OpPost Op = "post"
	// OpBrief renders the wake message for the pending events.
	OpBrief   Op = "brief"
	OpRefHead Op = "refhead"
	// OpCommit is the second phase of a round whose reply asked Commit: the
	// core has durably saved that reply (the critic, with the records it
	// prepared) and calls the plugin again in the same round, with the same
	// CommitToken, to do the one irreversible thing it prepared (approve:
	// the POST). Only the sources in the core's commit allowlist may ask.
	OpCommit Op = "commit"
)

// Event is a model.Event on the wire. model.Event keeps its full text out of
// every persisted form (json:"-"); the trigger rules match on that text, so
// the wire carries it explicitly.
type Event struct {
	model.Event
	Text string `json:"text,omitempty"`
	// Inbox names the inbox items this event produced, so the core can drop
	// them with the event when a trigger rule says drop.
	Inbox []string `json:"inbox,omitempty"`
}

func Wire(evs []model.Event) []Event {
	out := make([]Event, len(evs))
	for i, e := range evs {
		out[i] = Event{Event: e, Text: e.Text}
	}
	return out
}

func Unwire(evs []Event) []model.Event {
	out := make([]model.Event, len(evs))
	for i, e := range evs {
		out[i] = e.Event
		out[i].Text = e.Text
	}
	return out
}

// Request is everything a plugin may know. It is the only input: a plugin
// keeps no state of its own between execs (its state rides in the critic's
// runtime and comes back in the Reply).
type Request struct {
	Protocol      int          `json:"protocol"`
	ProtocolMinor int          `json:"protocol_minor"`
	Op            Op           `json:"op"`
	Critic        model.Critic `json:"critic"`
	// Snapshot is the previous round's snapshot on OpRound, and the current
	// one on OpPost and OpBrief.
	Snapshot *model.Snapshot `json:"snapshot,omitempty"`
	// Seat is the aria holding the critic's alert target (keel names it).
	Seat string `json:"seat,omitempty"`
	// Me is the operator's upstream login, when the core already knows it.
	Me     string `json:"me,omitempty"`
	DryRun bool   `json:"dry_run,omitempty"`
	// GH and Host are the core's --gh and --host flags.
	GH   string `json:"gh,omitempty"`
	Host string `json:"host,omitempty"`
	// CredHost is the one host the GitHub credential may go to
	// (model.Trusted.CredHost). Empty: none, and CredHostHelp says how to
	// configure one.
	CredHost     string `json:"cred_host,omitempty"`
	CredHostHelp string `json:"cred_host_help,omitempty"`

	// Keys are the role-form keys the source reads (model.SourceReads): its
	// holder-edited configuration, read fresh every round.
	Keys map[string]json.RawMessage `json:"keys,omitempty"`

	// Inputs are the keys of the critic's inputs form (the scout: merge rule,
	// ledger acks), read by the core each round.
	Inputs map[string]json.RawMessage `json:"inputs,omitempty"`
	// Board is the board form's owner marks (keys prs, items), read-only,
	// read by the core each round (the scout's merge checklist).
	Board map[string]json.RawMessage `json:"board,omitempty"`
	// Children are the critic's child forms, key -> @id, and Owned each
	// child's holder-owned keys (model.ChildOwnerKeys; the GitHub cache:
	// model.GHCacheChildReadKeys) and its target-aria, read by the core each
	// round (keel branches, the GitHub cache).
	Children map[string]string `json:"children,omitempty"`
	// OwnKeys are the role-form keys the source's own patterns name (the
	// scout's pr:* and issue:*), as on the form this round: what the plugin
	// wrote and may need to remove.
	OwnKeys []string                              `json:"own_keys,omitempty"`
	Owned   map[string]map[string]json.RawMessage `json:"owned,omitempty"`
	// FormBudget is the most the critic's form state may hold, in bytes (the
	// core's form.Budget(): 3/32 of figaro's store segment). 0: the core did not
	// say; a plugin keeps its own default. Sent to the scout.
	FormBudget int `json:"form_budget,omitempty"`

	// Wake are the child keys whose forms a seat changed since the last
	// round (the GitHub cache, A3 write-on-change). A round with Wake set is
	// a WRITE-ONLY round: it writes those entities' pending changes and reads
	// nothing else; reads keep their cadence. Empty: an ordinary round.
	Wake []string `json:"wake,omitempty"`

	// Arias is the aria store, read by the core (roster plugin only).
	Arias []model.Aria `json:"arias,omitempty"`

	Posts   map[string]*model.Post `json:"posts,omitempty"`   // OpPost
	Pending []Event                `json:"pending,omitempty"` // OpBrief
	Retry   int                    `json:"retry,omitempty"`   // OpBrief
	Doc     string                 `json:"doc,omitempty"`
	Ref     string                 `json:"ref,omitempty"`
	// CommitToken is minted by the core for each round of a two-phase source
	// (random, 16 hex) and sent with both its OpRound and its OpCommit: a
	// record prepared under another token was not saved-then-committed in
	// this round, and is never acted on.
	CommitToken string `json:"commit_token,omitempty"`
}

// Ping is a one-line message the core sends to a role (the scout: a material
// issue change to the owner role of each PR linking it).
type Ping struct {
	To   string `json:"to"` // a role form, @<id>
	Text string `json:"text"`
}

// FormWrite is one write to a form the core keeps for the critic. Exactly one
// target: Inputs, the critic's inputs form (the scout's ledger outbox: Set's
// ledger_outbox members merged into the form's, a null member removed), or
// Key, a child form (keel branches: minted by the core on its first write,
// kept in runtime.children with a ChildLease lifetime). Set and Unset are
// top-level keys; Retire (child only) renames the form ebac-archived-... and
// stops renewing it, after this write's Set and Unset.
type FormWrite struct {
	Inputs bool                       `json:"inputs,omitempty"`
	Key    string                     `json:"key,omitempty"`
	Set    map[string]json.RawMessage `json:"set,omitempty"`
	Unset  []string                   `json:"unset,omitempty"`
	Retire bool                       `json:"retire,omitempty"`
	// Keep (with Retire): the core records the archived form in
	// runtime.archived_children until its lease ends, so a later Unarchive can put it
	// back (#71gg D1: an idle issue of ours keeps its praxis on its form).
	Keep bool `json:"keep,omitempty"`
	// Unarchive (child only, nothing else set): runtime.archived_children[Key] goes
	// back among the children under its child name, its lease renewed. Its
	// form gone, a new one is minted (empty: the plugin sees its keys lost).
	Unarchive bool `json:"unarchive,omitempty"`
	// Expect (child only) are keys as this round's Request.Owned carried
	// them: the write lands only if each still holds that value, checked and
	// written in one versioned commit. Else nothing of it lands (a seat
	// edited the form meanwhile), nor do the writes after it; forms_landed
	// says so and the plugin redoes them next round against the edit.
	Expect map[string]json.RawMessage `json:"expect,omitempty"`
	// ExpectAbsent (child only) are keys absent when this round read the
	// form: the write lands only if each is still absent.
	ExpectAbsent []string `json:"expect_absent,omitempty"`
	// Queue (the GitHub cache only, #165) is a team queue form's @id: Set holds exactly one work entry,
	// queue.<word>-<word> (the form's contract v0), and nothing else is set. The core writes it only when the
	// form is in the critic's trusted queue_write, the entry carries a praxis_id, kind work and state posted, and
	// the key is free; an entry with the same praxis_id is left (exists), another one is never overwritten
	// (collision). A refusal never fails the reply: it is recorded in runtime.queue_results.
	Queue string `json:"queue,omitempty"`
}

// Gone is one resource the plugin has given up on (form key gone.<Key>).
type Gone struct {
	Key      string `json:"key"`
	Resource string `json:"resource"`
	Since    string `json:"since"`
	Error    string `json:"error"`
	Action   string `json:"action"`
}

type Reply struct {
	Protocol      int `json:"protocol"`
	ProtocolMinor int `json:"protocol_minor,omitempty"`
	// Name and Sources answer OpHello.
	Name    string   `json:"name,omitempty"`
	Sources []string `json:"sources,omitempty"`

	// Critic is the critic as the plugin leaves it. The core adopts only the
	// fields a source owns (see Adopt); everything else stays the core's.
	Critic *model.Critic `json:"critic,omitempty"`
	// Snapshot, when set, is saved as the critic's snapshot.
	Snapshot *model.Snapshot            `json:"snapshot,omitempty"`
	Events   []Event                    `json:"events,omitempty"`
	Inbox    map[string]model.InboxItem `json:"inbox,omitempty"`
	// Set and Unset are role-form keys the source owns (threads, authored,
	// blind, ...). The core writes a key only when its value changed.
	Set   map[string]json.RawMessage `json:"set,omitempty"`
	Unset []string                   `json:"unset,omitempty"`
	Gone  []Gone                     `json:"gone,omitempty"`
	// Pings are one-line messages to roles (the scout and keel branches;
	// ValidatePings).
	Pings []Ping `json:"pings,omitempty"`
	// Forms are writes to forms the core keeps for the critic (the scout's
	// inputs form outbox, keel branches' child forms), validated whole
	// (ValidateForms) before any of the reply is applied.
	Forms []FormWrite `json:"forms,omitempty"`
	// Wake are one-off messages for the alert target (blind, gone).
	Wake []string `json:"wake,omitempty"`
	// Rewake asks for a write-only round of one child at a time (child key ->
	// RFC 3339): the github cache's PR body renderer waits for a seat's
	// body edit to settle before it renders (a later edit moves it again).
	Rewake map[string]string `json:"rewake,omitempty"`
	// Me is the operator's upstream login, if the plugin resolved it.
	Me string `json:"me,omitempty"`
	// Quiet says the round was one upstream long-poll, held open for its wait,
	// that returned nothing new and left the reply empty of work: the
	// scheduler may start the next round at once.
	Quiet bool `json:"quiet,omitempty"`
	// Done ends the round early: effects are applied, nothing is delivered.
	Done bool `json:"done,omitempty"`
	// Error fails the round after its effects are applied.
	Error string `json:"error,omitempty"`
	// Commit asks the core to persist this reply, then call the plugin with
	// OpCommit in the same round (two-phase sources only; a commit reply may
	// not ask again).
	Commit bool `json:"commit,omitempty"`
	// Archive asks the core to run its archival check (PR sources).
	Archive bool `json:"archive,omitempty"`
	// Outbox says this source carries posts: the core flushes the outbox
	// through OpPost after the round.
	Outbox bool `json:"outbox,omitempty"`

	Posts map[string]*model.Post `json:"posts,omitempty"` // OpPost
	Brief string                 `json:"brief,omitempty"` // OpBrief
	Rev   string                 `json:"rev,omitempty"`

	// Log lines go to the core's output, prefixed by nothing.
	Log []string `json:"log,omitempty"`

	// Telemetry is the round's record (one JSON object, at most
	// MaxTelemetry bytes): the core exports it over OTLP (a log record, and
	// the metrics its "metrics" member names).
	Telemetry json.RawMessage `json:"telemetry,omitempty"`

	// Spend is what the round spent on the critic's credential, by limit
	// ("graphql" points, "rest" calls): the core settles its budget with it.
	// A plugin that reports none settles at nothing spent.
	Spend []model.Spend `json:"spend,omitempty"`
}

// Logf appends one line to the reply's log.
func (r *Reply) Logf(format string, args ...any) {
	r.Log = append(r.Log, sprintf(format, args...))
}

// SetKey sets a role-form key to v.
func (r *Reply) SetKey(key string, v any) {
	if r.Set == nil {
		r.Set = map[string]json.RawMessage{}
	}
	r.Set[key] = model.MustJSON(v)
}

// Adopt copies the fields a source owns from the plugin's critic onto the
// core's. Identity, mode, grants, delivery, triggers, the outbox
// watermark and archival stay the core's whatever the plugin returns.
func Adopt(core, from *model.Critic) {
	if from == nil {
		return
	}
	core.PRs = from.PRs
	r, f := &core.Runtime, &from.Runtime
	r.LastSuccess = f.LastSuccess
	r.LastError = f.LastError
	r.ConsecutiveFailures = f.ConsecutiveFailures
	r.GoneStreak = f.GoneStreak
	r.Probe, r.EditsSince = f.Probe, f.EditsSince
	r.PRBatch, r.ProbeBatch = f.PRBatch, f.ProbeBatch
	r.Teams = f.Teams
	r.Author = f.Author
	r.Keel = f.Keel
	r.BandHub = f.BandHub
	r.Scout = f.Scout
	r.KeelBranches = f.KeelBranches
	r.GHCache = f.GHCache
	r.Roster = f.Roster
	r.Releases = f.Releases
	r.OrgApprove = f.OrgApprove
	r.GoalBeat = f.GoalBeat
	r.ApprovePosts = f.ApprovePosts
	r.Stopped = f.Stopped
	r.StopReason = f.StopReason
}
