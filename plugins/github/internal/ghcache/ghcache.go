package ghcache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gluck/ebac/sdk/forge"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// GitHub is what a round reads: aliased GraphQL answered alias by alias
// (points; a missing PR is a NOT_FOUND on its path, never a failed call) and
// pull heads over ls-refs (0 quota). forge.GH is the real one.
type GitHub interface {
	GraphQLPartial(ctx context.Context, query string) (json.RawMessage, []forge.GQLError, error)
	PullHeads(ctx context.Context, repo string, prs []int) (map[int]string, error)
	// Mutate is one GraphQL write (slice 3: sync.go).
	Mutate(ctx context.Context, mutation string, vars map[string]string) (json.RawMessage, error)
}

// MaxForm caps an entity form's gh + parsed + sync (DESIGN 10: 16 KB).
const MaxForm = 16 * 1024

// MaxErrors caps sync.errors.
const MaxErrors = 10

// State is the plugin's runtime state (runtime.gh_cache), opaque to the core.
type State struct {
	Entities map[string]*Entity `json:"entities,omitempty"` // by child key
	SearchAt time.Time          `json:"search_at,omitzero"` // the last marks read with searches
	// Wrote are the child keys of the last reply's form writes, in order: the
	// core's runtime.forms_landed says how many landed; the rest are redone.
	Wrote []string `json:"wrote,omitempty"`
	// Creates are the issues asked on the register (create.go), by praxis id.
	Creates map[string]*Create `json:"creates,omitempty"`
	// PRNews are the pull requests asked on the register (prnew.go), by id.
	PRNews map[string]*PRCreate `json:"pr_news,omitempty"`
	// Drift are the repos' PR templates' blobs as last read, Imports the
	// body import requests (drift.go).
	Drift   map[string]*Drift  `json:"drift,omitempty"`
	Imports map[string]*Import `json:"imports,omitempty"`
	// OurIssues are the issues (and pull requests, prnew.go) the cache
	// created (child key -> ref): tracked like an explicit rule's, for as
	// long as they live.
	OurIssues map[string]Ref `json:"our_issues,omitempty"`
	// Idle are the PRs retired to give a waiting create (or an issue of ours,
	// or a PR back from idle) a slot (#71y): held only by an author search,
	// idle the longest. Each stays out while its updatedAt and head are those
	// it was retired at, and comes back as a new PR when either moves.
	Idle map[string]IdlePR `json:"idle,omitempty"`
	// IdleIssues are the issues of ours retired at the cap for a PR of ours
	// (#71gg): idle the longest, nothing open on them. Each stays out (and
	// out of OurIssues) while its updatedAt and comment count are those it
	// was retired at; when either moves it is ours again, and its new form
	// gets its praxis back byte for byte.
	IdleIssues map[string]*IdleIssue `json:"idle_issues,omitempty"`
	// RegHash is the hash of the register's sync key as last written: it is
	// written again only when it changes.
	RegHash string `json:"reg_hash,omitempty"`
	// DeepBatch is how many entities one deep read asks next round (0:
	// DeepBatch): halved after a deep read slower than forge.SlowReply, one
	// more each round without one (#121: GHE cuts a reply at about 10 s).
	DeepBatch int `json:"deep_batch,omitempty"`
}

// Entity is one tracked PR's or issue's bookkeeping.
type Entity struct {
	Kind    string    `json:"kind,omitempty"` // KindIssue, or "" for a PR
	Repo    string    `json:"repo"`
	N       int       `json:"n"`
	Rule    int       `json:"rule"`
	Tier    string    `json:"tier"`
	Since   time.Time `json:"since"`
	Seen    time.Time `json:"seen"`              // last round a rule matched it
	State   string    `json:"state,omitempty"`   // OPEN | CLOSED | MERGED, from the newest marks or deep read
	Mark    Mark      `json:"mark"`              // as of the last deep read
	MarkAt  time.Time `json:"mark_at,omitzero"`  // the last marks read of it
	DeepAt  time.Time `json:"deep_at,omitzero"`  // the last deep read whose form was written
	Digest  string    `json:"digest,omitempty"`  // hash of the gh + parsed last written
	EndedAt time.Time `json:"ended_at,omitzero"` // first seen closed, merged or untracked
	// AuthorOnly: at the last complete search only author searches matched
	// it (no label or title tag search, no explicit number): it may yield its
	// slot to a waiting create (#71y).
	AuthorOnly bool `json:"author_only,omitempty"`
	// NotFound: consecutive reads that answered NOT_FOUND for it (#124): it is
	// dropped at NotFoundAfter; any answer resets it.
	NotFound int `json:"not_found,omitempty"`
	// Mine: at the last complete search an author search for Pass.Ours found
	// it, a PR of ours (#71gg): it never yields its slot to the #71y idle path.
	Mine bool `json:"mine,omitempty"`
	// PraxisBody is the hash of the body the cache last rendered from the
	// issue's praxis keys and GitHub took (#71aa): a praxis change renders a
	// body with another hash, and it is written while GitHub still has this
	// one (or, before any, the body the cache last read).
	PraxisBody string `json:"praxis_body,omitempty"`
	// PraxisSeen is the hash of the praxis keys the body was last rendered
	// from (or, for an issue the cache created, first seen with: its body was
	// rendered at create). Another hash is a praxis change.
	PraxisSeen string `json:"praxis_seen,omitempty"`
	// PraxisTitle is the hash of the title the cache last rendered from the
	// praxis keys and GitHub took (#71dd): written while GitHub still has it
	// (or, before any, the title the cache last read).
	PraxisTitle string `json:"praxis_title,omitempty"`
	// Unsettled: GitHub answered UNKNOWN mergeability at the last deep read.
	// The marks carry mergeability, so its settling moves the mark; a PR
	// GitHub keeps at UNKNOWN is still read deep every UnknownEvery, so a
	// stuck answer cannot freeze its form.
	Unsettled bool `json:"unsettled,omitempty"`
	// Redo: read and write it again this round (its last write did not land,
	// or its deep read failed).
	Redo bool `json:"redo,omitempty"`
	// Epoch is the DeepEpoch of its last deep read (#71ee).
	Epoch int `json:"epoch,omitempty"`
	// ThreadsWait: since when its review threads wait for later pages (#116): the round's page budget goes to the PR
	// waiting longest; zero once read whole.
	ThreadsWait time.Time `json:"threads_wait,omitzero"`
	// Render is the RenderEpoch the issue's praxis title and body were last
	// judged at (#71dd2): a lower one is read deep once and judged again.
	Render int `json:"render,omitempty"`

	// The write path (sync.go). Base and RO are what the form showed when
	// the sync last agreed with GitHub (Pend until its write lands); Alarms
	// and Conflicts are mirrored to sync.alarm / sync.conflicts until fixed
	// or acked; Tries counts a push's stale or failed rounds; Sent are the
	// hashes of replies posted (never posted twice).
	Base      *Base                      `json:"base,omitempty"`
	RO        string                     `json:"ro,omitempty"`
	Pend      *Agreed                    `json:"pend,omitempty"`
	pushing   *Pushed                    // this round's own GitHub writes (sync.go), into Pend
	Alarms    map[string]Alarm           `json:"alarms,omitempty"`
	Conflicts map[string]json.RawMessage `json:"conflicts,omitempty"`
	Tries     map[string]int             `json:"tries,omitempty"`
	Sent      []string                   `json:"sent,omitempty"`
	// OursThreads are, per review thread longer than ThreadLast, our comments
	// in it as of a full read at its count N (#45): read again only when N moves.
	OursThreads map[string]OursThread `json:"ours_threads,omitempty"`
	// CommentNew are the comment creates asked on the form (create.go), by
	// client key.
	CommentNew map[string]*CommentNew `json:"comment_new,omitempty"`
	// Ended is, while the entity is ended, its form's write fields as last
	// written or read (labels, draft, resolved; no comments): a form that
	// moves off them was edited by a seat, and that edit is reverted with an
	// ended-edit alarm (#71s). shown is this round's gh written, as such.
	Ended *Base `json:"ended,omitempty"`
	// Over are the over-bound episodes the entity is in, by field (comments,
	// state; #71v): the alarm is raised, and the maintainer woken, once on
	// entering; a seat's ack clears the alarm but not the episode, so it is
	// not raised again while the entity stays over; leaving clears both and
	// pings once.
	Over map[string]*OverEpisode `json:"over,omitempty"`
	// PB is an enrolled PR's body renderer state (prbody.go).
	PB *PBState `json:"pb,omitempty"`
	// MergeIn is the hash of the form's merge key (a seat's main-side red
	// citations) at the last merge_ready: another value asks for a deep read.
	MergeIn string `json:"merge_in,omitempty"`
	// Imported: a body import read this PR into its form (drift.go).
	Imported bool `json:"imported,omitempty"`
	shown    *Base
	// CacheHash is the hash of the cache its form holds (#71gg D1,
	// entitycache.go): the fields above past the index live there.
	CacheHash string `json:"cache_hash,omitempty"`
	// PrevCacheHash is the hash of the cache its form held before this
	// round's write (#71gg D1): a write that did not land leaves it there.
	PrevCacheHash string `json:"prev_cache_hash,omitempty"`
	// PrevBase and PrevRO are the base and read-only hash this round agreed
	// before its writes, when the cache PrevCacheHash names holds another
	// (#71gg D1): a write carrying this round's cache that does not land
	// leaves that cache, and the base is taken from here.
	PrevBase *Base  `json:"prev_base,omitempty"`
	PrevRO   string `json:"prev_ro,omitempty"`
	// PrevPB is the PR body bookkeeping our own body write left this round,
	// kept with PrevBase: GitHub holds that body whether the write lands.
	PrevPB    *PBState `json:"prev_pb,omitempty"`
	startBase *Base    // the base after this round's landing step (entitycache.go)
	startRO   string
	hydrated  bool     // its cache was read back from its form this round
	cachedPB  *PBState // the PR body bookkeeping its cache holds
	// unconfirmed: its first cache write is not yet read back from its form:
	// the state keeps it whole (entitycache.go)
	unconfirmed bool
	// cold: the core holds its form but did not read it this round; its cache
	// is unknown, so it is neither read deep nor written (#71gg D1).
	cold bool
	// cachedBase and cachedRO are the base and read-only hash its cache
	// holds; landedPend the agreement that landed on them this round: a
	// cache that moved by that alone is not written again (#71gg D1).
	cachedBase *Base
	cachedRO   string
	landedPend *Agreed
}

// OverEpisode is one over-bound episode: since when, and the clean reads in
// a row since (comments leave after OverLeaveReads of them).
type OverEpisode struct {
	Since time.Time `json:"since"`
	Last  time.Time `json:"last"` // the last read found over (a state episode ends only on a deep read after it)
	Clean int       `json:"clean,omitempty"`
}

// OverLeaveReads is how many deep reads in a row must leave none of ours out
// before an over-bound.comments episode ends: a long thread read whole one
// round and only its newest the next must not end and restart it (#71v).
const OverLeaveReads = 2

// MaxState bounds the plugin's part of the critic form, runtime.gh_cache and
// track together (#71s): figaro refuses a form state past 196,608 B and the
// critic form carries more than this plugin's keys. Since #71gg D1 the state
// is an index (entitycache.go): an entity's comment hashes, body base and
// threads are its form's, so nothing of them is cut for the state. Past
// MaxState the round says so (the register's state-headroom alarm reads the
// same size).
const MaxState = 128 * 1024

// boundState ends the over-bound.state episodes of the cut before #71gg D1:
// an entity read deep since its cut has its hashes back (#71bb2); one whose
// hashes are still dropped stays over until its next deep read.
func boundState(r *Result, sy *syncer) {
	if n := len(mustJSON(r.State)) + len(mustJSON(r.Track)); n > MaxState {
		sy.logf("state %d B is past its bound %d B (an index: too many entities tracked)", n, MaxState)
	}
	for k, e := range r.State.Entities {
		if o := e.Over["state"]; o != nil && e.DeepAt.After(o.Last) {
			sy.overLeave(k, e, "state", 1)
		}
	}
}

// shed drops the write path's bookkeeping (base, read-only hash, pending
// agreement, retry counts, the long threads' ours cache); alarms, conflicts,
// the reply hashes posted and the comment creates asked stay.
func (e *Entity) shed() {
	e.Base, e.RO, e.Pend, e.Tries, e.OursThreads, e.pushing, e.PB = nil, "", nil, nil, nil, nil, nil
	// Nothing of it is written any more: its over-bound episodes end, quietly.
	for field := range e.Over {
		delete(e.Alarms, AlarmOverBound+"."+field)
	}
	e.Over = nil
}

// OursThread is our comments in one long review thread, read whole at N.
type OursThread struct {
	N        int                      `json:"n"`
	Comments map[string]CachedComment `json:"comments,omitempty"`
	Partial  bool                     `json:"partial,omitempty"` // more than the first 100 comments: ours past them unread
}

// MaxFullThreads bounds the long threads read whole in one round, over every
// deep batch (one point each at most; the rest, and their entities, are read
// again next round).
const MaxFullThreads = 20

// Pass is one round's input.
type Pass struct {
	Config    *Config
	ClosedTTL time.Duration
	Now       time.Time
	// Children are the child forms the core holds (runtime.children: key ->
	// @id) and Landed how many of the last reply's form writes landed
	// (runtime.forms_landed).
	Children map[string]string
	Landed   int
	// Archived are the forms the core keeps archived for the cache
	// (runtime.archived_children): the idle issues of ours, each until its lease ends.
	Archived map[string]model.ArchivedChild
	// Owned are the entity forms' gh and sync as the core read them this
	// round (Request.Owned); nil: the core passed none (no write path).
	Owned map[string]map[string]json.RawMessage
	// Auth says why a write may not go out ("" if it may): the trusted
	// scope (model.AuthorizeGHWrite). nil refuses every write.
	Auth func(e model.GHEntity, field string) string
	// Maintainer is the trusted role the alarms wake; Critic names the
	// forms in the pings.
	Maintainer string
	Critic     string
	// Ours is the trusted account login whose texts are ours (lower case
	// compare): their bodies are trimmed last; the issues and comments the
	// cache creates are made as it.
	Ours string
	// PraxisNew are the register's ours.praxis_new requests (create.go),
	// PRNew its ours.pr_new requests (prnew.go).
	PraxisNew map[string]json.RawMessage
	PRNew     map[string]json.RawMessage
	// Import are the register's ours.prbody_import requests (drift.go).
	Import map[string]json.RawMessage
	// Schemas are the trusted PR body schemas by repo (prbody.go).
	Schemas map[string]json.RawMessage
	// Disclose replaces the disclose list's verdict (tests); nil is the list.
	Disclose func(string) string
	// Wake are the entities a seat changed (Request.Wake): a non-empty Wake
	// makes the round WRITE-ONLY (A3): no ls-refs, no searches, no marks;
	// only these entities, and only if their form asks for a write, are read
	// fresh and written. Every other entity is left as it was.
	Wake map[string]bool
}

// Result is what a round produces.
type Result struct {
	State State
	Forms []plugin.FormWrite
	Track map[string]Track
	Pings []plugin.Ping
	Log   []string
	// Telemetry is the round's record (telemetry.go).
	Telemetry Telemetry
	// Register is the register's sync key (create.go): written whole.
	Register map[string]any
	// Rewake are timed write-only rounds by child key (Reply.Rewake): the
	// PR body renderer's settle.
	Rewake map[string]time.Time
}

// Track is one line of the register's index (role form key track).
type Track struct {
	Form  string `json:"form"` // the child key; the core names the form ebac-<critic>-<key>
	Rule  int    `json:"rule"`
	Tier  string `json:"tier"`
	Since string `json:"since"`
	State string `json:"state"`
}

// SyncKey is the entity form's sync key.
type SyncKey struct {
	Version string   `json:"version"` // head|updated_at|state|rollup at the read
	At      string   `json:"at"`
	Errors  []string `json:"errors,omitempty"`
	Trimmed []string `json:"trimmed,omitempty"` // fields cut to fit MaxForm
	// Alarm is sync.alarm.<kind>.<field> (DESIGN 8) and Conflicts the
	// form's values GitHub's overrode (sync.conflicts.<field>).
	Alarm     map[string]map[string]Alarm `json:"alarm,omitempty"`
	Conflicts map[string]json.RawMessage  `json:"conflicts,omitempty"`
	// CommentNew is sync.comment_new.<client key> (create.go).
	CommentNew map[string]any `json:"comment_new,omitempty"`
}

func (e *Entity) ended() bool { return e.State == "MERGED" || e.State == "CLOSED" }

// hasForm: the entity's child form exists or a write of it is in flight.
func hasForm(p Pass, k string, e *Entity) bool { _, ok := p.Children[k]; return ok || e.Digest != "" }

// aliasErrs splits a partial answer's errors: NOT_FOUND on a PR alias
// (path [rN, pN]) names a missing PR; an error under a PR alias is that PR's;
// anything else fails the call.
func aliasErrs(errs []forge.GQLError, aliases map[string]string) (missing map[string]bool, per map[string][]string, other error) {
	missing, per = map[string]bool{}, map[string][]string{}
	for _, e := range errs {
		if len(e.Path) >= 2 && (strings.HasPrefix(e.Path[1], "p") || strings.HasPrefix(e.Path[1], "i") || strings.HasPrefix(e.Path[1], "e")) {
			if repo, ok := aliases[e.Path[0]]; ok {
				var n int
				if _, err := fmt.Sscanf(e.Path[1][1:], "%d", &n); err == nil {
					k := ChildKey(repo, n)
					switch e.Path[1][0] {
					case 'i':
						k = IssueKey(repo, n)
					case 'e':
						k = eitherKey(repo, n) // the caller resolves it to the listed entity (#124)
					}
					if len(e.Path) == 2 && e.Type == "NOT_FOUND" {
						missing[k] = true
					} else {
						per[k] = append(per[k], cut(fmt.Sprintf("%s: %s %s", strings.Join(e.Path[2:], "."), e.Type, e.Message), 200))
					}
					continue
				}
			}
		}
		if other == nil {
			other = fmt.Errorf("graphql: %s %s at %s", e.Type, e.Message, strings.Join(e.Path, "."))
		}
	}
	return missing, per, other
}

// Run is one round.
func Run(ctx context.Context, gh GitHub, prev State, p Pass) (Result, error) {
	r := Result{State: State{Entities: map[string]*Entity{}, SearchAt: prev.SearchAt, Creates: map[string]*Create{}, OurIssues: map[string]Ref{},
		RegHash: prev.RegHash, DeepBatch: prev.DeepBatch}}
	for k, e := range prev.Entities {
		c := *e
		r.State.Entities[k] = &c
	}
	// Creations carry over every round (create.go): their record-first rule
	// rests on this state, and so does the tracking of the issues they made.
	for id, c := range prev.Creates {
		cc := *c
		r.State.Creates[id] = &cc
	}
	maps.Copy(r.State.OurIssues, prev.OurIssues)
	if len(prev.Drift) > 0 {
		r.State.Drift = map[string]*Drift{}
		for repo, d := range prev.Drift {
			dd := *d
			r.State.Drift[repo] = &dd
		}
	}
	if len(prev.Imports) > 0 {
		r.State.Imports = map[string]*Import{}
		for id, im := range prev.Imports {
			c := *im
			c.Missing = maps.Clone(im.Missing)
			r.State.Imports[id] = &c
		}
	}
	if len(prev.PRNews) > 0 {
		r.State.PRNews = map[string]*PRCreate{}
		for id, c := range prev.PRNews {
			cc := *c
			r.State.PRNews[id] = &cc
		}
	}
	if len(prev.Idle) > 0 { // #71y: the PRs retired for a create stay out until they move
		r.State.Idle = maps.Clone(prev.Idle)
	}
	if len(prev.IdleIssues) > 0 { // #71gg: the issues retired for a PR of ours stay out until they move
		r.State.IdleIssues = map[string]*IdleIssue{}
		for k, ii := range prev.IdleIssues {
			c := *ii
			r.State.IdleIssues[k] = &c
		}
	}
	ents := r.State.Entities
	now := p.Now.UTC()
	wakeOnly := len(p.Wake) > 0
	inScope := func(k string) bool { return !wakeOnly || p.Wake[k] }
	logf := func(f string, a ...any) { r.Log = append(r.Log, fmt.Sprintf(f, a...)) }
	retire := map[string]bool{}
	// #71gg D1: an issue back from idle whose form is live again is tracked
	// again (its cache read back below), its record done.
	for k, ii := range r.State.IdleIssues {
		if _, held := p.Children[k]; held && ii.Back && ents[k] == nil && ii.Entity != nil {
			c := *ii.Entity
			c.Redo = true // it moved: read deep now its form is live
			ents[k] = &c
			r.State.OurIssues[k] = ii.Ref
			delete(r.State.IdleIssues, k)
		}
	}
	hyd := hydrate(p, ents, logf)

	// 0. Landing: the last reply's writes past forms_landed did not land;
	// an entity written but not among the core's children was never minted.
	// Both are read and written again. A child the core holds that the
	// cache no longer tracks (a retire that did not land) is retired again.
	// why is each entity's reason to be read deep this round (telemetry):
	// the first reason set wins.
	why := map[string]string{}
	for k, e := range ents {
		if e.Redo {
			why[k] = "retry" // the last round's deep read failed or its write did not land
		}
	}
	redoBecause := func(k string, e *Entity, reason string) {
		e.Redo = true
		if why[k] == "" || why[k] == "retry" {
			why[k] = reason
		}
	}
	unlanded := map[string]bool{}
	if p.Landed < len(prev.Wrote) {
		logf("%d of %d form write(s) of the last round did not land: redone", len(prev.Wrote)-p.Landed, len(prev.Wrote))
		for _, k := range prev.Wrote[p.Landed:] {
			unlanded[k] = true
			if e := ents[k]; e != nil {
				redoBecause(k, e, "unlanded")
				e.Digest = "" // what was sent never landed: the rewrite must not be skipped as unchanged
				e.Ended = nil // what the form shows is unknown: taken again from the form
			}
		}
	}
	// A base agreed last round counts once the form shows it: its write
	// landed (or was not needed). An unlanded one is dropped: the form still
	// shows the old base, and a diff against the new one would read GitHub's
	// pulled change as a seat's edit and push it back.
	for k, e := range ents {
		if e.cold {
			if e.Pend != nil && unlanded[k] {
				e.Pend.Kept = true // its write did not land: so it stays, whatever reply comes between
			}
			continue // its base is unknown this round: its agreement waits with it
		}
		if !e.hydrated {
			e.cachedBase, e.cachedRO, e.cachedPB = e.Base, e.RO, e.PB // its cache is the state's (migration, or a test's round in memory)
		}
		switch {
		case e.Pend != nil && (e.Pend.Landed || !unlanded[k] && !e.Pend.Kept):
			e.landPend() // #71gg D1: kept in the index until its cache is written with it (entitycache.go)
		case e.Pend != nil && e.Pend.Pushed != nil && e.Base != nil:
			// The form write did not land, but our GitHub writes did: GitHub
			// and the base agree on those fields (a form still showing the
			// old value asks to write it back).
			b := e.Pend.Pushed.onto(*e.Base)
			e.Base = &b
		}
		e.Pend = nil
	}
	for _, e := range ents {
		e.startBase, e.startRO = e.Base, e.RO
	}
	for k, e := range ents {
		if _, ok := p.Children[k]; !ok && (e.Digest != "" || hyd.unminted[k]) && !e.Redo {
			redoBecause(k, e, "unminted")
		}
	}
	for k := range p.Children {
		if ents[k] == nil {
			retire[k] = true
		}
	}

	// 1. Pull heads over ls-refs, every round, 0 quota: a moved head is read
	// in full now, whatever its tier.
	moved := map[string]bool{}
	var open []Ref
	for _, e := range ents {
		if !e.ended() && e.Kind != KindIssue && !wakeOnly { // ls-refs knows pull heads only
			open = append(open, refOf(e))
		}
	}
	repos, byR := byRepo(open)
	for _, repo := range repos {
		heads, err := gh.PullHeads(ctx, repo, byR[repo])
		if err != nil {
			logf("ls-refs %s: %v (marks decide this round)", repo, err)
			continue
		}
		for _, n := range byR[repo] {
			e := ents[ChildKey(repo, n)]
			if h, ok := heads[n]; ok && h != e.Mark.Head {
				moved[ChildKey(repo, n)] = true
			}
		}
	}

	// 2. One marks read: the searches when the fastest rule is due, and the
	// due tracked PRs the searches do not answer (warm, cold, explicit,
	// ended or no longer matching).
	fastest := ColdEvery
	for _, rl := range p.Config.Rules {
		if d, _ := Every(rl.Tier); d < fastest {
			fastest = d
		}
	}
	// The searches find NEW PRs; they never run faster than the hot tier: a
	// front rule's PRs are read by alias every tick, its search every 5 min (#107).
	searchEvery := max(fastest, HotEvery)
	searches := Searches(p.Config)
	doSearch := !wakeOnly && len(searches) > 0 && !now.Before(r.State.SearchAt.Add(searchEvery))
	inSearch := map[string]bool{}
	matched := map[string]int{}        // the first rule that matched each PR this round
	by := map[string]map[string]bool{} // the selectors (ByAuthor, ...) that found each PR this round
	mine := map[string]bool{}          // PRs an author search for p.Ours found this round (#71gg)
	explicit := map[string]int{}
	for i, rl := range p.Config.Rules {
		for _, n := range rl.PRs {
			k := ChildKey(rl.Repo, n)
			if ik := IssueKey(rl.Repo, n); ents[k] == nil && ents[ik] != nil {
				k = ik // resolved as an issue (#124)
			}
			if _, ok := explicit[k]; !ok {
				explicit[k] = i
			}
			if ents[k] == nil {
				ents[k] = &Entity{Repo: rl.Repo, N: n, Rule: i, Tier: tierOr(rl.Tier), Since: now}
			}
		}
		for _, n := range rl.Issues {
			k := IssueKey(rl.Repo, n)
			if pk := ChildKey(rl.Repo, n); ents[k] == nil && ents[pk] != nil {
				k = pk // resolved as a PR (#124)
			}
			if _, ok := explicit[k]; !ok {
				explicit[k] = i
			}
			if ents[k] == nil {
				ents[k] = &Entity{Kind: KindIssue, Repo: rl.Repo, N: n, Rule: i, Tier: tierOr(rl.Tier), Since: now}
			}
		}
	}
	for k, ref := range r.State.OurIssues {
		if ents[k] == nil {
			ents[k] = &Entity{Kind: KindIssue, Repo: ref.Repo, N: ref.N, Tier: "hot", Since: now, Seen: now}
		}
	}
	var due []Ref
	for k, e := range ents {
		every, _ := Every(e.Tier)
		if e.ended() || !e.EndedAt.IsZero() {
			every = ColdEvery // closed, merged or no longer matching: only its end is news
		}
		// A searched PR is asked by its alias too (the same call): one that
		// left the search shows why (merged, closed) in this very round.
		if !wakeOnly && !moved[k] && (e.MarkAt.IsZero() || !now.Before(e.MarkAt.Add(every))) {
			ref := refOf(e)
			_, ref.Either = explicit[k] // a listed number resolves as what it is (#124)
			due = append(due, ref)
		}
	}
	if !wakeOnly {
		// #71gg: an idle issue of ours is asked its mark each round (one node):
		// it comes back when it moves.
		for k, ii := range r.State.IdleIssues {
			if ents[k] == nil {
				due = append(due, ii.Ref)
			}
		}
	}
	marks := map[string]Mark{}
	missing := map[string]bool{}
	unresolved := map[string]int{} // listed numbers GitHub resolves to nothing, by key: their rule (#124)
	complete := true               // every search answered whole (no PR past SearchFirst)
	if doSearch || len(due) > 0 {
		var ss []Search
		if doSearch {
			ss = searches
		}
		aliases := repoAliases(due)
		data, errs, err := gh.GraphQLPartial(ctx, MarksQuery(ss, due))
		if err != nil {
			return r, fmt.Errorf("marks read: %w", err)
		}
		miss, _, other := aliasErrs(errs, aliases)
		if other != nil {
			return r, fmt.Errorf("marks read: %w", other)
		}
		for k := range miss {
			repo, n, ok := parseEitherKey(k)
			if !ok {
				continue
			}
			// #124: a listed number GitHub has no issue or PR for is dropped
			// like any other and named on the register; the round goes on.
			delete(miss, k)
			listed := IssueKey(repo, n)
			if _, ok := explicit[listed]; !ok {
				listed = ChildKey(repo, n)
			}
			miss[listed] = true
			unresolved[listed] = explicit[listed]
		}
		missing = miss
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return r, fmt.Errorf("marks read: decode: %w", err)
		}
		for _, s := range ss {
			var sr struct {
				IssueCount int        `json:"issueCount"`
				Nodes      []MarkNode `json:"nodes"`
			}
			if err := json.Unmarshal(raw[s.Alias], &sr); err != nil {
				return r, fmt.Errorf("marks read: %s: %w", s.Alias, err)
			}
			if sr.IssueCount > SearchFirst {
				complete = false
				logf("search %s (%s): %d PRs, only the first %d read; nothing untracked this round", s.Alias, s.Query, sr.IssueCount, SearchFirst)
			}
			for _, n := range sr.Nodes {
				if n.Number == 0 {
					continue
				}
				k := ChildKey(s.Repo, n.Number)
				inSearch[k] = true
				marks[k] = n.Mark()
				if ents[k] == nil {
					ents[k] = &Entity{Repo: s.Repo, N: n.Number, Rule: s.Rule, Tier: tierOr(p.Config.Rules[s.Rule].Tier), Since: now}
				}
				if r0, ok := matched[k]; !ok || s.Rule < r0 {
					matched[k] = s.Rule
				}
				if by[k] == nil {
					by[k] = map[string]bool{}
				}
				by[k][s.By] = true
				if s.By == ByAuthor && p.Ours != "" && strings.EqualFold(s.Author, p.Ours) {
					mine[k] = true
				}
			}
		}
		if doSearch {
			r.State.SearchAt = now
		}
		for alias, repo := range aliases {
			var nodes map[string]json.RawMessage
			if err := json.Unmarshal(raw[alias], &nodes); err != nil {
				return r, fmt.Errorf("marks read: %s: %w", alias, err)
			}
			for name, node := range nodes {
				if len(node) == 0 || string(node) == "null" {
					continue
				}
				if strings.HasPrefix(name, "e") {
					// #124: an explicit number, resolved as what it is.
					var t struct {
						Typename string `json:"__typename"`
						Number   int    `json:"number"`
					}
					if err := json.Unmarshal(node, &t); err != nil || t.Number == 0 {
						return r, fmt.Errorf("marks read: %s.%s: %v", alias, name, err)
					}
					var k string
					if t.Typename == "PullRequest" {
						var n MarkNode
						if err := json.Unmarshal(node, &n); err != nil {
							return r, fmt.Errorf("marks read: %s.%s: %w", alias, name, err)
						}
						k = ChildKey(repo, n.Number)
						marks[k] = n.Mark()
					} else {
						var n IssueMarkNode
						var is struct {
							IState string `json:"istate"`
						}
						if err := json.Unmarshal(node, &n); err != nil || json.Unmarshal(node, &is) != nil {
							return r, fmt.Errorf("marks read: %s.%s: %v", alias, name, err)
						}
						n.State = is.IState // eitherIssueSel's alias
						k = IssueKey(repo, n.Number)
						marks[k] = n.Mark()
					}
					resolveListed(ents, explicit, repo, t.Number, k, logf)
					continue
				}
				if strings.HasPrefix(name, "i") {
					var n IssueMarkNode
					if err := json.Unmarshal(node, &n); err != nil {
						return r, fmt.Errorf("marks read: %s.%s: %w", alias, name, err)
					}
					marks[IssueKey(repo, n.Number)] = n.Mark()
					continue
				}
				var n MarkNode
				if err := json.Unmarshal(node, &n); err != nil {
					return r, fmt.Errorf("marks read: %s.%s: %w", alias, name, err)
				}
				marks[ChildKey(repo, n.Number)] = n.Mark()
			}
		}
		for k, m := range marks {
			if e := ents[k]; e != nil {
				e.MarkAt, e.State, e.NotFound = now, m.State, 0
			}
		}
	}
	for k, rule := range explicit {
		if wakeOnly {
			break // nothing was read: no rule matched anything new
		}
		if r0, ok := matched[k]; !ok || rule < r0 {
			matched[k] = rule
		}
	}
	for k, rule := range matched {
		e := ents[k]
		e.Seen, e.Rule, e.Tier = now, rule, tierOr(p.Config.Rules[rule].Tier)
	}
	for k := range r.State.OurIssues {
		if _, ok := matched[k]; !ok && ents[k] != nil {
			ents[k].Seen = now // ours: tracked without a rule
		}
	}
	if doSearch && complete {
		// #71y: what holds each PR, as of this complete search.
		for k, e := range ents {
			if e.Kind == KindIssue {
				continue
			}
			_, isExplicit := explicit[k]
			b := by[k]
			e.AuthorOnly = b[ByAuthor] && !b[ByLabel] && !b[ByTitle] && !isExplicit
			e.Mine = mine[k]
		}
	}
	returning := idleBack(&r.State, ents, marks, by, mine, explicit, doSearch && complete, now, logf)
	idleIssuesBack(&r.State, ents, marks, missing, now, logf)

	// 3. Lifetimes: a PR that does not resolve (deleted, an issue number) is
	// dropped (one GitHub has answered before only after NotFoundAfter reads
	// in a row: a transient NOT_FOUND must not retire a form, #124); an ended
	// or no longer matching one keeps its form for ClosedTTL, then retires
	// (renamed; its lease lapses).
	for k := range missing {
		if notFoundKept(ents[k], k, logf) {
			continue
		}
		what := "a PR"
		if e := ents[k]; e != nil && e.Kind == KindIssue {
			what = "an issue"
		}
		logf("%s: not found (deleted, transferred or not %s): dropped", k, what)
		if e := ents[k]; e != nil && hasForm(p, k, e) {
			retire[k] = true
		}
		delete(ents, k)
	}
	for k, e := range ents {
		if wakeOnly {
			break // lifetimes move on reads, and a write-only round reads nothing
		}
		isExplicit := trackedExplicitly(k, explicit, r.State.OurIssues)
		gone := e.ended() || (doSearch && complete && !inSearch[k] && !isExplicit)
		switch {
		case !gone:
			e.EndedAt = time.Time{}
		case e.EndedAt.IsZero():
			e.EndedAt = now
		case !now.Before(e.EndedAt.Add(p.ClosedTTL)):
			if hasForm(p, k, e) {
				retire[k] = true
			}
			delete(ents, k)
		}
	}

	// 4. The cap: at most Config.Max forms (#71w). The creates waiting for a
	// slot are demand like new PRs and outrank them: over the cap, the
	// longest-ended forms retire first (in any round: it needs no read), then
	// new PRs past what is left are not admitted (logged). For a critic that
	// creates issues (Ours), PR tracking uses at most Max - reserve_ours
	// forms; our issues and the creates use the reserve and any free slot.
	var withForm, freshOurs, freshPRs, ended []string
	idled := map[string]*Entity{} // the issues of ours archived idle this round: their cache goes to their form (#71gg D1)
	prsHeld := 0
	for k, e := range ents {
		_, ours := r.State.OurIssues[k]
		switch {
		case hasForm(p, k, e):
			withForm = append(withForm, k)
			if !ours {
				prsHeld++
			}
			if !e.EndedAt.IsZero() {
				ended = append(ended, k)
			}
		case ours:
			freshOurs = append(freshOurs, k)
		default:
			freshPRs = append(freshPRs, k)
		}
	}
	if wakeOnly {
		freshPRs = nil // a write-only round admits nothing (it searched nothing)
	}
	waiting := waitingCreates(r.State.Creates)
	sort.Slice(ended, func(i, j int) bool {
		a, b := ents[ended[i]], ents[ended[j]]
		if !a.EndedAt.Equal(b.EndedAt) {
			return a.EndedAt.Before(b.EndedAt)
		}
		return ended[i] < ended[j]
	})
	evict := func(over int, prsOnly bool) {
		kept := ended[:0]
		for _, k := range ended {
			_, ours := r.State.OurIssues[k]
			if over > 0 && !(prsOnly && ours) {
				retire[k] = true
				delete(ents, k)
				withForm = slices.DeleteFunc(withForm, func(x string) bool { return x == k })
				if !ours {
					prsHeld--
				}
				over--
				continue
			}
			kept = append(kept, k)
		}
		ended = kept
	}
	limit, prLimit := maxForms(p.Config), maxForms(p.Config)
	if creates := p.Ours != ""; creates {
		prLimit -= reserveOurs(p.Config) // the reserve is for a critic that creates issues
	}
	// PR room: past the PR limit an ended PR yields to a new one.
	evict(min(len(freshPRs), prsHeld+len(freshPRs)-prLimit), true)
	admit := min(len(freshPRs), max(prLimit-prsHeld, 0))
	// The cap: the held forms, our issues to enrol, the waiting creates and
	// the new PRs the PR limit admits.
	evict(len(withForm)+len(freshOurs)+waiting+admit-limit, false)
	// #71y: a cap still full of LIVE forms. A waiting create, an issue of
	// ours to enrol or a PR back from idle takes the slot of the PR idle the
	// longest that only an author search holds (never one a label, a title
	// tag or an explicit number holds, never one with a write, an alarm or a
	// want open); it comes back when its updatedAt or head moves.
	// #71z: an entity an explicit rule asks for by number is demand too; it
	// is admitted against the cap alone (the PR limit is for the searches).
	back := 0
	var freshExplicit []string
	for _, k := range freshPRs {
		if _, ok := explicit[k]; ok {
			freshExplicit = append(freshExplicit, k)
		} else if returning[k] && !mine[k] {
			// a PR of ours back from idle takes an idle issue of ours' slot
			// (below), never another PR's (#71gg)
			back++
		}
	}
	freshPRs = slices.DeleteFunc(freshPRs, func(k string) bool { _, ok := explicit[k]; return ok })
	idledPRs := 0
	if over := len(withForm) + len(freshOurs) + waiting + back + len(freshExplicit) - limit; over > 0 && waiting+len(freshOurs)+back+len(freshExplicit) > 0 {
		for _, k := range idleCandidates(p, ents, withForm, r.State.OurIssues, returning, mine) {
			if over <= 0 {
				break
			}
			e := ents[k]
			m, ok := marks[k]
			if !ok {
				m = e.Mark
			}
			if r.State.Idle == nil {
				r.State.Idle = map[string]IdlePR{}
			}
			r.State.Idle[k] = IdlePR{UpdatedAt: m.UpdatedAt, Head: m.Head, At: now}
			logf("%s: idle since %s, held only by an author rule: retired for a waiting create (back when it changes)", k, idleSince(e).UTC().Format(time.RFC3339))
			retire[k] = true
			delete(ents, k)
			withForm = slices.DeleteFunc(withForm, func(x string) bool { return x == k })
			prsHeld--
			over--
			idledPRs++
		}
		trimIdle(r.State.Idle)
	}
	// #71gg review I3: an issue of ours back from idle mints only into a free
	// slot; at a full cap it stays idle (its mark is asked again next round).
	if over := len(withForm) + len(freshOurs) + waiting - limit; over > 0 {
		// A moved issue of ours first takes the slot of the issue of ours idle
		// the longest with nothing open (an issue for an issue, never a PR).
		var backs []string
		for _, k := range slices.Sorted(slices.Values(freshOurs)) {
			if ii := r.State.IdleIssues[k]; ii != nil && ii.Back {
				backs = append(backs, k)
			}
		}
		if n := min(over, len(backs)); n > 0 {
			ev := evictIdleIssues(p, &r.State, ents, marks, explicit, n, retire, idled, backs, now, logf)
			for _, k := range ev {
				withForm = slices.DeleteFunc(withForm, func(x string) bool { return x == k })
				over--
			}
		}
		for _, k := range slices.Sorted(slices.Values(freshOurs)) {
			ii := r.State.IdleIssues[k]
			if over <= 0 || ii == nil || !ii.Back {
				continue
			}
			ii.Back = false
			delete(ents, k)
			delete(r.State.OurIssues, k)
			freshOurs = slices.DeleteFunc(freshOurs, func(x string) bool { return x == k })
			over--
			logf("%s: idle issue of ours moved, but the cap is full: stays idle", k)
		}
	}
	sort.Slice(freshExplicit, func(i, j int) bool { return freshExplicit[i] < freshExplicit[j] })
	roomAll := limit - len(withForm) - len(freshOurs) - waiting
	admitE := max(min(roomAll, len(freshExplicit)), 0)
	explicitWaiting := freshExplicit[admitE:]
	for _, k := range explicitWaiting {
		delete(ents, k)
	}
	if len(explicitWaiting) > 0 {
		logf("cap %d forms: %d explicit-rule entit(ies) wait for a slot (no author-only PR to retire): %s", limit,
			len(explicitWaiting), strings.Join(explicitWaiting, ","))
	}
	room := min(roomAll-admitE, prLimit-prsHeld)
	if cutAt := max(min(room, len(freshPRs)), 0); cutAt < len(freshPRs) {
		// Admit a PR back from idle first (it moved), then the first rules,
		// then the newest numbers.
		sort.Slice(freshPRs, func(i, j int) bool {
			a, b := ents[freshPRs[i]], ents[freshPRs[j]]
			if returning[freshPRs[i]] != returning[freshPRs[j]] {
				return returning[freshPRs[i]]
			}
			if a.Rule != b.Rule {
				return a.Rule < b.Rule
			}
			return a.N > b.N
		})
		// #71gg: a PR of ours the cap would leave out takes the slot of the
		// issue of ours idle the longest with nothing open on it (only while
		// the PR limit has room: an issue's slot is not a PR slot).
		var oursCut []string
		for _, k := range freshPRs[cutAt:] {
			if mine[k] {
				oursCut = append(oursCut, k)
			}
		}
		if need := min(len(oursCut), prLimit-prsHeld-cutAt); need > 0 {
			evicted := evictIdleIssues(p, &r.State, ents, marks, explicit, need, retire, idled, oursCut, now, logf)
			for _, k := range evicted {
				withForm = slices.DeleteFunc(withForm, func(x string) bool { return x == k })
			}
			if n := len(evicted); n > 0 {
				in := map[string]bool{}
				for _, k := range oursCut[:n] {
					in[k] = true
				}
				rest := slices.DeleteFunc(slices.Clone(freshPRs[cutAt:]), func(k string) bool { return in[k] })
				freshPRs = append(append(slices.Clone(freshPRs[:cutAt]), oursCut[:n]...), rest...)
				cutAt += n
			}
			if len(evicted) < need {
				logf("cap %d forms: %d PR(s) of ours wait: no issue of ours to retire (idle, nothing open, its record within the state bound): %s",
					limit, need-len(evicted), strings.Join(oursCut[len(evicted):need], ","))
			}
		}
		for _, k := range freshPRs[cutAt:] {
			delete(ents, k)
		}
		if cutAt < len(freshPRs) {
			logf("cap %d forms: %d PR(s) not tracked: %s (PRs at most %d, %d create(s) waiting)", limit,
				len(freshPRs)-cutAt, strings.Join(freshPRs[cutAt:], ","), prLimit, waiting)
		}
	}
	for k := range returning {
		if ents[k] != nil {
			delete(r.State.Idle, k) // back: tracked again (one not admitted stays idle, back next round)
		}
	}
	// One alarm while our issues crowd the PRs out (wick-cymbal, #71y): PR
	// tracking under MinTrackedPRs with the slots held by our issues.
	ourHeld := len(withForm) - prsHeld
	crowded := p.Ours != "" && prsHeld < MinTrackedPRs && (idledPRs > 0 || ourHeld+len(freshOurs)+waiting > limit-MinTrackedPRs)
	// #71gg D1: an issue of ours back from idle that the cap admitted is
	// unarchived (tracked again once its form is live); an idle one alarms
	// before its archived form lapses.
	var idleAlarms [][2]string
	r.Forms = append(r.Forms, unarchiveBacks(p, &r.State, ents, idled, func(k, d string) { idleAlarms = append(idleAlarms, [2]string{k, d}) }, now, logf)...)

	// 4b. The entity forms as the core read them: acked alarms clear; a form
	// asking for a write, edited outside its write fields or unparseable is
	// read deep this round (the three-way runs on a fresh GitHub read).
	sy := &syncer{ctx: ctx, gh: gh, p: p, now: now, logf: logf, children: p.Children, inflight: inFlight(&r.State), pbEdits: map[string]int{}}
	sy.driftCheck(&r.State, wakeOnly)
	sy.drift = r.State.Drift
	for _, k := range slices.Sorted(maps.Keys(hyd.lost)) {
		if e := ents[k]; e != nil {
			sy.alarm(k, e, AlarmCacheLost, "cache", hyd.lost[k]+": its bookkeeping is rebuilt from GitHub and its form, so a form edit not yet written to GitHub may be overwritten", nil, nil, nil)
		}
	}
	forms := map[string]*formView{}
	forced := map[string]bool{}
	renderDue := map[string]bool{} // issues with praxis judged by an older renderer (#71dd2)
	for k, e := range ents {
		owned, ok := p.Owned[k]
		if !ok || !inScope(k) {
			continue
		}
		fv := readForm(owned)
		forms[k] = fv
		for _, key := range fv.acks {
			if _, had := e.Alarms[key]; had {
				delete(e.Alarms, key)
				switch key {
				case AlarmConflict + "." + FieldBodyAlarm:
					// acked: the body as GitHub has it now is the one re-rendered over
					e.PraxisBody, e.PraxisSeen = "", PraxisAcked
				case AlarmConflict + "." + FieldTitleAlarm:
					// acked: the title as GitHub has it now is the one re-rendered over
					e.PraxisTitle, e.PraxisSeen = "", PraxisAcked
				}
				_, field, _ := strings.Cut(key, ".")
				delete(e.Conflicts, field)
				delete(e.Tries, field)
				redoBecause(k, e, "ack")
				forced[k] = true
				logf("%s: sync.alarm.%s acked: cleared", k, key)
			}
		}
		if e.Kind == KindIssue && hasPraxis(fv.praxisRaw) {
			// #71aa: a praxis change (adopt, edit) re-renders the body: read it
			// deep now, so the write runs on a fresh GitHub read.
			switch _, created := r.State.OurIssues[k]; {
			case created && e.PraxisSeen == "":
				// Created by the cache: its body was rendered from these keys
				// at create. Seeded here, not rewritten (no deploy catch-up).
				e.PraxisSeen, e.Render = hash12(string(fv.praxisRaw)), RenderEpoch
			case hash12(string(fv.praxisRaw)) != e.PraxisSeen:
				redoBecause(k, e, "praxis")
			}
			// An ended issue keeps no base, so it is never judged: not due.
			renderDue[k] = e.Render < RenderEpoch && e.EndedAt.IsZero()
		}
		switch {
		case fv.bad != nil:
			redoBecause(k, e, "unparseable")
		case fv.gh != nil && e.Base == nil && e.EndedAt.IsZero():
			// No base yet (a form written before the write path, or an
			// entity back from its end): read it deep now, so a base is
			// agreed within one round. An ended one has none (shed).
			redoBecause(k, e, "no-base")
		case fv.gh != nil && e.Base != nil && pending(fv.gh, e.Base), len(fv.want.New) > 0, pbPending(fv, e), len(fv.mergeRaw) > 0 && hash12(string(fv.mergeRaw)) != e.MergeIn:
			redoBecause(k, e, "pending-write")
		case fv.gh != nil && ((e.RO != "" && roHash(fv.gh) != e.RO) || len(fv.unknown) > 0):
			redoBecause(k, e, "form-edit")
		}
	}

	// 5. Deep reads: new entities, moved marks (mergeability and the checks
	// digest included), moved heads and redos (a pending write among them).
	var deep []Ref
	var epochDue []string // read deep last at a lower DeepEpoch or judged by an older renderer, nothing else due (#71ee, #71dd2)
	for k, e := range ents {
		if e.cold {
			continue // its cache is unknown this round (#71gg D1)
		}
		if wakeOnly && !(p.Wake[k] && seatAsked[why[k]]) {
			continue // a write-only round reads only what a seat asked to write
		}
		m, ok := marks[k]
		stuck := e.Unsettled && !now.Before(e.DeepAt.Add(UnknownEvery))
		if moved[k] || e.Redo || (ok && (e.DeepAt.IsZero() || m != e.Mark || stuck)) {
			deep = append(deep, refOf(e))
			r.Telemetry.Deep = append(r.Telemetry.Deep, deepWhy(k, e, moved[k], why[k], ok, m, stuck))
		} else if !wakeOnly && !e.DeepAt.IsZero() && (e.Epoch < DeepEpoch || renderDue[k]) {
			epochDue = append(epochDue, k)
		}
	}
	sort.Strings(epochDue)
	for _, k := range epochDue[:min(len(epochDue), EpochPerRound)] {
		why := "epoch"
		if ents[k].Epoch >= DeepEpoch {
			why = "render" // only its praxis render is older (#71dd2)
		}
		deep = append(deep, refOf(ents[k]))
		r.Telemetry.Deep = append(r.Telemetry.Deep, DeepRec{PR: ents[k].N, Repo: ents[k].Repo, Why: why})
	}
	sort.Slice(deep, func(i, j int) bool {
		if deep[i].Repo != deep[j].Repo {
			return deep[i].Repo < deep[j].Repo
		}
		return deep[i].N < deep[j].N
	})
	pageBudget := MaxPageAliasesPerRound // later thread pages, over every batch of this round (#116)
	batch := deepBatchOf(prev.DeepBatch)
	var parts [][]Ref
	for i := 0; i < len(deep); i += batch {
		parts = append(parts, deep[i:min(i+batch, len(deep))])
	}
	slow := false
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		aliases := repoAliases(part)
		redo := func(why string) {
			logf("deep read of %d PR(s): %s (read again next round)", len(part), why)
			for _, ref := range part {
				kind := KindPR
				if ref.Issue {
					kind = KindIssue
				}
				if e := ents[keyOf(kind, ref.Repo, ref.N)]; e != nil {
					e.Redo = true
				}
			}
		}
		start := replyClock()
		data, errs, err := gh.GraphQLPartial(ctx, DeepQuery(part))
		if replyClock().Sub(start) > forge.SlowReply {
			slow = true
		}
		if err != nil && errors.Is(err, forge.ErrTruncated) {
			// #121: GitHub cut the reply short. Halves answer sooner: ask
			// them (each may split again); one entity cut short is named and
			// read again next round, and the rest are written.
			if len(part) > 1 {
				mid := len(part) / 2
				logf("deep read of %d PR(s): reply truncated: split into %d + %d", len(part), mid, len(part)-mid)
				parts = append([][]Ref{part[:mid], part[mid:]}, parts...)
				continue
			}
			kind := KindPR
			if part[0].Issue {
				kind = KindIssue
			}
			redo(keyOf(kind, part[0].Repo, part[0].N) + ": reply truncated")
			continue
		}
		if err != nil {
			redo(err.Error())
			continue
		}
		miss, per, other := aliasErrs(errs, aliases)
		if other != nil {
			redo(other.Error())
			continue
		}
		var items []deepItem
		var raw map[string]map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			redo("decode: " + err.Error())
			continue
		}
		for k := range miss {
			if notFoundKept(ents[k], k, logf) {
				continue
			}
			logf("%s: not found at the deep read: dropped", k)
			if e := ents[k]; e != nil && hasForm(p, k, e) {
				retire[k] = true
			}
			delete(ents, k)
		}
		for alias, repo := range aliases {
			for name, node := range raw[alias] {
				if len(node) == 0 || string(node) == "null" {
					continue
				}
				// An issue is read as a PR with no PR-only parts (asPR), and
				// its gh carries only what an issue has (GHOfIssue).
				var k string
				var pr *PR
				var g GH
				var mark Mark
				var isIssue bool
				if strings.HasPrefix(name, "i") {
					var is Issue
					if err := json.Unmarshal(node, &is); err != nil {
						logf("%s.%s: decode: %v (read again next round)", alias, name, err)
						continue
					}
					k, pr, g, mark, isIssue = IssueKey(repo, is.Number), is.asPR(), GHOfIssue(&is), is.Mark(), true
				} else {
					pr = &PR{}
					if err := json.Unmarshal(node, pr); err != nil {
						logf("%s.%s: decode: %v (read again next round)", alias, name, err)
						continue
					}
					k, g, mark = ChildKey(repo, pr.Number), GHOf(pr), pr.Mark()
				}
				e := ents[k]
				if e == nil {
					continue
				}
				items = append(items, deepItem{k: k, e: e, pr: pr, g: g, mark: mark, issue: isIssue})
			}
		}
		// Review threads past the first page (#116): read by cursor, bounded.
		pageThreads(ctx, gh, items, &pageBudget, now, logf)
		// Our comments deeper in a long thread than its newest ThreadLast: read
		// whole once per count, so a seat can edit ours wherever it sits.
		if p.Ours != "" {
			sy.oursThreads(items)
		}
		for _, it := range items {
			k, e, pr, g, mark := it.k, it.e, it.pr, it.g, it.mark
			// A long thread left unread whole (the round's MaxFullThreads spent)
			// reads the entity again next round.
			e.Mark, e.DeepAt, e.MarkAt, e.State, e.Redo, e.NotFound = mark, now, now, pr.State, it.again, 0
			e.Epoch = DeepEpoch
			e.Unsettled = e.Kind != KindIssue && pr.State == "OPEN" && (pr.Mergeable == "UNKNOWN" || pr.MergeSt == "UNKNOWN")
			_, held := p.Children[k]
			fv := forms[k]
			if p.Owned != nil && held && fv == nil {
				// The core could not read the form: writing it blind could
				// clobber a seat's edit. Read and written next round.
				e.Redo = true
				logf("%s: form unreadable this round: not written", k)
				continue
			}
			g, notes := sy.entity(k, e, pr, g, fv)
			pb := sy.prbody(k, e, pr, fv)
			mr := sy.mergeReady(k, e, pr, g, fv)
			if fv != nil {
				e.MergeIn = ""
				if len(fv.mergeRaw) > 0 { // only a form with a merge key costs state (#71s bound)
					e.MergeIn = hash12(string(fv.mergeRaw))
				}
			}
			var wantSet json.RawMessage
			var shown map[string]any
			if fv != nil && (len(fv.want.New) > 0 || len(e.CommentNew) > 0) {
				author := ""
				if pr.Author != nil {
					author = pr.Author.Login
				}
				kind := "pr"
				if e.Kind == KindIssue {
					kind = "issue"
				}
				wantSet, shown = sy.comments(k, e, model.GHEntity{Repo: e.Repo, Kind: kind, N: e.N, Author: author}, pr.ID, fv.want)
			}
			fw, digest, final := entityWrite(k, pr, g, append(per[k], notes...), e, now, p.Ours, shown)
			if wantSet != nil {
				fw.Set["want"] = wantSet
				digest += "+want"
			}
			if pb.body != nil {
				fw.Set["body"] = pb.body
				digest += "+body:" + hash12(string(pb.body))
			}
			if mr != nil {
				fw.Set["merge_ready"] = mr
				digest += "+merge:" + hash12(string(mr))
			}
			if pb.prbody != nil {
				fw.Set["prbody"] = pb.prbody
				digest += "+prbody:" + hash12(string(pb.prbody))
			}
			e.Pend.RO = roHash(&final)
			if digest != e.Digest || !held || forced[k] || (fv != nil && !sameJSON(fv.ghRaw, fw.Set["gh"])) {
				if fv != nil {
					// Every key this write overwrites must still be as the
					// core read it, including absent (a seat creating it
					// meanwhile moved the form).
					fw.Expect = map[string]json.RawMessage{}
					if len(fv.ghRaw) > 0 {
						fw.Expect["gh"] = fv.ghRaw
					} else {
						fw.ExpectAbsent = append(fw.ExpectAbsent, "gh")
					}
					if len(fv.syncRaw) > 0 {
						fw.Expect["sync"] = fv.syncRaw
					} else {
						fw.ExpectAbsent = append(fw.ExpectAbsent, "sync")
					}
					if _, ok := fw.Set["want"]; ok {
						fw.Expect["want"] = fv.want.raw
					}
					for key, raw := range map[string]json.RawMessage{"body": fv.bodyRaw, "prbody": fv.prbodyRaw} {
						if _, ok := fw.Set[key]; !ok {
							continue
						}
						if len(raw) > 0 {
							fw.Expect[key] = raw
						} else {
							fw.ExpectAbsent = append(fw.ExpectAbsent, key)
						}
					}
				}
				r.Forms = append(r.Forms, fw)
				e.Digest = digest
			}
		}
	}
	if len(deep) > 0 {
		next := min(DeepBatch, batch+1)
		if slow {
			next = max(1, batch/2)
		}
		if next != batch {
			logf("deep read batch %d -> %d next round (a reply slower than %s: %v)", batch, next, forge.SlowReply, slow)
		}
		r.State.DeepBatch = next
		if next == DeepBatch {
			r.State.DeepBatch = 0
		}
	}
	// 6. Creations asked on the register (create.go).
	// The round's whole child set must stay within the cap: creations get
	// the slots the held forms and this round's entity mints leave (less
	// its retires).
	planned := 0
	for _, f := range r.Forms {
		if _, held := p.Children[f.Key]; !held && !f.Retire {
			planned++
		}
	}
	written := map[string]bool{}
	for _, f := range r.Forms {
		written[f.Key] = true
	}
	for k := range retire {
		if _, held := p.Children[k]; held && !written[k] {
			planned-- // a slot freed, unless the same round writes the form again
		}
	}
	cr := &creator{s: sy, st: &r.State, p: p, reg: map[string]any{}, planned: planned}
	for _, k := range explicitWaiting {
		cr.regAlarm(AlarmExplicitWaiting, k, map[string]any{"max": limit,
			"detail": "asked by an explicit rule, but every form slot holds a live form no create may retire (label, title tag, explicit, ours, or with a write open): raise config.max (at most 90), narrow the rules, or close our issues"})
	}
	for _, a := range idleAlarms {
		cr.regAlarm(AlarmIdleLease, a[0], map[string]any{"detail": a[1]})
	}
	if crowded {
		cr.regAlarm(AlarmIssuesCrowding, "prs", map[string]any{"prs": prsHeld, "our_issues": ourHeld, "max": limit,
			"detail": fmt.Sprintf("issues crowding PRs (%d our issues open): only %d PRs tracked; close or merge our issues, or narrow the rules", ourHeld, prsHeld)})
	}
	for _, fw := range cr.issues(p.PraxisNew) {
		// A mint of a form this round writes anyway is folded into that write
		// (two writes of one new child would set praxis twice).
		merged := false
		for i := range r.Forms {
			if r.Forms[i].Key == fw.Key && !r.Forms[i].Retire {
				for k, v := range fw.Set {
					if _, has := r.Forms[i].Set[k]; !has || k == "praxis" {
						r.Forms[i].Set[k] = v
					}
				}
				r.Forms[i].ExpectAbsent = append(r.Forms[i].ExpectAbsent, "praxis")
				merged = true
			}
		}
		if !merged {
			r.Forms = append(r.Forms, fw)
		}
	}
	// Pull requests asked on the register (prnew.go): a mint of a form this
	// round writes anyway is folded into that write.
	cr.driftAlarms()
	for _, fw := range append(cr.prs(p.PRNew), cr.imports(p.Import, ents, forms)...) {
		merged := false
		for i := range r.Forms {
			if r.Forms[i].Key == fw.Key && !r.Forms[i].Retire {
				for k, v := range fw.Set {
					if _, has := r.Forms[i].Set[k]; !has {
						r.Forms[i].Set[k] = v
					}
				}
				r.Forms[i].ExpectAbsent = append(r.Forms[i].ExpectAbsent, fw.ExpectAbsent...)
				merged = true
			}
		}
		if !merged {
			r.Forms = append(r.Forms, fw)
		}
	}
	r.Forms = restoreIdleIssues(p, &r.State, r.Forms, func(k, d string) { cr.regAlarm(AlarmIdleLease, k, map[string]any{"detail": d}) })
	for k := range r.State.OurIssues {
		if ents[k] == nil {
			delete(r.State.OurIssues, k)
		}
	}
	for k := range r.State.OurIssues {
		delete(retire, k) // ours: enrolled (an adopt may have found a form minted in a round whose state was lost)
	}
	for k := range retire {
		if _, held := p.Children[k]; held { // never minted: nothing to retire
			ii := r.State.IdleIssues[k]
			keep := ii != nil && ii.Entity != nil && !ii.Back // an idle issue of ours: archived whole, kept (#71gg D1)
			r.Forms = append(r.Forms, plugin.FormWrite{Key: k, Retire: true, Keep: keep})
		}
	}

	// An ended entity (closed, merged or no longer matching) keeps its form
	// for ClosedTTL as a read-only mirror: its write path is shed, so the
	// runtime holds only what its lifetime needs (#71s). Back from its end,
	// it is read deep for a new base (no-base above).
	for k, e := range ents {
		switch {
		case e.EndedAt.IsZero():
			e.Ended = nil
		case e.shown != nil:
			e.Ended = e.shown
		case e.Ended == nil && forms[k] != nil && forms[k].gh != nil:
			e.Ended = mirrorOf(forms[k].gh)
		}
		e.shown = nil
		if !e.EndedAt.IsZero() {
			e.shed()
		}
	}

	r.Track = trackOf(ents)
	boundState(&r, sy)
	r.Rewake = sy.rewakes
	r.Pings = sy.pings(p.Critic)
	r.Telemetry.finish(now, len(ents), len(due), doSearch, inSearch, due, r.Forms, sy)
	sort.Slice(r.Forms, func(i, j int) bool { return r.Forms[i].Key < r.Forms[j].Key })
	head, rest := cacheWrites(p, ents, idled, r.Forms, logf)
	r.Forms = append(head, rest...)
	for _, f := range r.Forms {
		r.State.Wrote = append(r.State.Wrote, f.Key)
	}
	logf("%s", stateLine(&r, p))
	// The register, last: its state-headroom alarm reads the round's
	// completed state (#71gg review r2 B3), raised while less than the
	// headroom is left or when an issue retire was refused for it, cleared
	// otherwise (the register's alarms are rebuilt every round).
	for k, rule := range unresolved {
		cr.regAlarm(AlarmUnresolved, k, map[string]any{"rule": rule,
			"detail": "a rule lists this number, and GitHub has no issue or pull request with it: dropped; remove it from the rule (#124)"})
	}
	if n := len(mustJSON(r.State)) + len(mustJSON(r.Track)); n > MaxState-IdleIssueMargin {
		cr.regAlarm(AlarmStateHeadroom, "state", map[string]any{"max": MaxState, "headroom": IdleIssueMargin,
			"detail": "the cache's state is within its headroom of the bound, or an issue of ours could not be retired for a PR of ours for it: close finished issues of ours, or move praxis snapshots out of the state (#71gg)"})
	}
	if h := hash12(string(mustJSON(cr.reg))); h != r.State.RegHash {
		r.Register, r.State.RegHash = cr.reg, h
	}
	logf("%d tracked, %d head move(s), %d due, search %v, %d deep, %d form write(s)", len(ents), len(moved), len(due), doSearch, len(deep), len(r.Forms))
	return r, nil
}

// seatAsked are the deep-read reasons a seat's form change gives: the ones a
// write-only round acts on (a stale redo or a missing base waits for the
// cadence round).
var seatAsked = map[string]bool{"pending-write": true, "ack": true, "form-edit": true, "unparseable": true, "praxis": true}

func tierOr(t string) string {
	if t == "" {
		return "hot"
	}
	return t
}

// trackedExplicitly: k is named by a rule (explicit) or is an issue the
// cache created (ours, tracked for as long as it lives): a search that does
// not return it does not end it.
func trackedExplicitly(k string, explicit map[string]int, ours map[string]Ref) bool {
	if _, ok := explicit[k]; ok {
		return true
	}
	_, ok := ours[k]
	return ok
}

// entityWrite builds one entity form write of g (GHOf(pr) after the sync),
// the digest of its gh, parsed, alarms and conflicts, and the gh as written
// (after trims). errs are the PR's partial-read errors and the sync's notes.
func entityWrite(key string, pr *PR, g GH, errs []string, e *Entity, now time.Time, ours string, commentNew map[string]any) (plugin.FormWrite, string, GH) {
	ps := Parse(pr)
	m := pr.Mark()
	sy := SyncKey{Version: m.Head + "|" + pr.UpdatedAt + "|" + pr.State + "|" + m.Rollup, At: now.Format(time.RFC3339),
		Alarm: syncKeyAlarms(e), Conflicts: e.Conflicts, CommentNew: commentNew}
	if len(sy.CommentNew) == 0 {
		sy.CommentNew = nil
	}
	if len(sy.Conflicts) == 0 {
		sy.Conflicts = nil
	}
	sy.Errors = append(append([]string{}, errs...), ps.Errors...)
	for _, c := range []struct {
		what      string
		got, want int
	}{
		{"threads", len(pr.Threads.Nodes), pr.Threads.TotalCount},
		{"reviews", len(pr.Reviews.Nodes), pr.Reviews.TotalCount},
		{"comments", len(pr.Comments.Nodes), pr.Comments.TotalCount},
		{"labels", len(pr.Labels.Nodes), pr.Labels.TotalCount},
		{"checks", checkCount(pr), checkTotal(pr)},
	} {
		if c.want > c.got {
			sy.Errors = append(sy.Errors, fmt.Sprintf("truncated: %s: %d of %d read (the newest)", c.what, c.got, c.want))
		}
	}
	if len(sy.Errors) > MaxErrors {
		sy.Errors = sy.Errors[:MaxErrors]
	}
	size := func() int { return len(mustJSON(g.wire())) + len(mustJSON(ps)) + len(mustJSON(sy)) }
	isOurs := func(c CachedComment) bool { return ours != "" && strings.EqualFold(c.Author, ours) }
	fits := func() bool { return size() <= MaxForm }
	// The texts go first (#45), ours last: others' thread comment bodies,
	// others' conversation comment bodies, the body's text, ours; each cut
	// to SectionHead and marked cut (an edit of it is refused).
	cutThreads := func(mine bool) {
		for id, t := range g.Threads {
			t.Comments = cutAll(t.Comments, func(c CachedComment) bool { return isOurs(c) == mine })
			g.Threads[id] = t
		}
	}
	for _, trim := range []struct {
		name string
		do   func()
	}{
		{"threads.comments", func() { cutThreads(false) }},
		{"comments", func() { g.Comments = cutAll(g.Comments, func(c CachedComment) bool { return !isOurs(c) }) }},
		{"body.text", func() {
			if len(g.Body.Text) > SectionHead {
				g.Body.Text, g.Body.Cut = cut(g.Body.Text, SectionHead), true
			}
		}},
		{"comments.ours", func() {
			g.Comments = cutAll(g.Comments, isOurs)
			cutThreads(true)
		}},
		// Many short comments still over the cap: drop them whole, oldest
		// first, others' before ours (comments_total keeps the real count).
		{"comments.dropped", func() { dropOldest(&g.Comments, func(c CachedComment) bool { return !isOurs(c) }, fits) }},
		{"threads.comments.dropped", func() { dropThreadComments(&g, func(c CachedComment) bool { return !isOurs(c) }, fits) }},
		{"comments.ours.dropped", func() {
			dropOldest(&g.Comments, isOurs, fits)
			dropThreadComments(&g, isOurs, fits)
		}},
		// #116 (12-02: a busy PR's 35 threads were all dropped): paths first, then the
		// RESOLVED threads (counted, readers add them back to the kept), and
		// only then, the open ones too (named: readers fail closed).
		{"threads.paths", func() {
			for id, t := range g.Threads {
				t.Path = ""
				g.Threads[id] = t
			}
		}},
		{"threads.resolved", func() {
			for id, t := range g.Threads {
				if t.Resolved && len(t.Replies) == 0 {
					delete(g.Threads, id)
					g.ThreadsResolvedCut++
				}
			}
		}},
		{"threads", func() {
			sy.Errors = append(sy.Errors, fmt.Sprintf("threads dropped to fit the form: %d open thread(s) not kept", len(g.Threads)))
			g.Threads = nil
		}},
		{"body.sections", func() { g.Body.Sections = nil }},
		{"reviews", func() { g.Reviews = nil }},
		{"checks.jobs_failed", func() {
			for _, c := range g.Checks {
				c.JobsFailed = nil
			}
		}},
	} {
		before := size()
		if before <= MaxForm {
			break
		}
		trim.do()
		if size() < before { // named only when it cut something
			sy.Trimmed = append(sy.Trimmed, trim.name)
		}
	}
	if n := size(); n > MaxForm {
		sy.Errors = append(sy.Errors, fmt.Sprintf("form %d bytes after every trim (cap %d)", n, MaxForm))
	}
	gj, pj := mustJSON(g.wire()), mustJSON(ps)
	return plugin.FormWrite{Key: key, Set: map[string]json.RawMessage{"gh": gj, "parsed": pj, "sync": mustJSON(sy)}},
		hash12(string(gj) + string(pj) + string(mustJSON(sy.Alarm)) + string(mustJSON(sy.Conflicts)) + string(mustJSON(sy.CommentNew))), g
}

// sameJSON: a and b are the same JSON value (key order and spacing aside).
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return string(mustJSON(x)) == string(mustJSON(y))
}

func checkCount(pr *PR) int {
	if len(pr.Commits.Nodes) == 0 || pr.Commits.Nodes[0].Commit.Rollup == nil {
		return 0
	}
	return len(pr.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes)
}

func checkTotal(pr *PR) int {
	if len(pr.Commits.Nodes) == 0 || pr.Commits.Nodes[0].Commit.Rollup == nil {
		return 0
	}
	return pr.Commits.Nodes[0].Commit.Rollup.Contexts.TotalCount
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// cutAll cuts the bodies of the comments which() picks to SectionHead,
// marked cut; a copy (the caller's map is GitHub's read).
func cutAll(cs map[string]CachedComment, which func(CachedComment) bool) map[string]CachedComment {
	if cs == nil {
		return nil
	}
	out := make(map[string]CachedComment, len(cs))
	for id, c := range cs {
		if which(c) && len(c.Body) > SectionHead {
			c.Body, c.Cut = cut(c.Body, SectionHead), true
		}
		out[id] = c
	}
	return out
}

// deepItem is one entity of a deep read, decoded, before its form is built.
type deepItem struct {
	k     string
	e     *Entity
	pr    *PR
	g     GH
	mark  Mark
	issue bool
	again bool // a long thread of it waits to be read whole: read it again next round
}

// oursThreads reads whole (once per comment count) the review threads longer
// than ThreadLast, keeps our comments in each and merges them into the gh the
// items will write. A failed read keeps the last known ones.
func (s *syncer) oursThreads(items []deepItem) {
	type want struct {
		item *deepItem
		id   string
		n    int
	}
	var need []want
	for i := range items {
		it := &items[i]
		if it.issue {
			continue
		}
		for id, t := range it.g.Threads {
			if t.N <= ThreadLast || !nodeIDRe.MatchString(id) {
				continue
			}
			if c, ok := it.e.OursThreads[id]; ok && c.N == t.N {
				continue
			}
			need = append(need, want{it, id, t.N})
		}
	}
	sort.Slice(need, func(i, j int) bool { return need[i].item.k+need[i].id < need[j].item.k+need[j].id })
	if left := max(MaxFullThreads-s.wholeRead, 0); len(need) > left {
		s.logf("%d long thread(s) to read whole: %d this round, the rest next", len(need), left)
		for _, w := range need[left:] {
			w.item.again = true
		}
		need = need[:left]
	}
	s.wholeRead += len(need)
	if len(need) > 0 {
		var b strings.Builder
		b.WriteString("{")
		for i, w := range need {
			fmt.Fprintf(&b, ` t%d: node(id:"%s"){... on PullRequestReviewThread{comments(first:100){totalCount nodes{%s}}}}`, i, w.id, commentSel)
		}
		b.WriteString("}")
		data, _, err := s.gh.GraphQLPartial(s.ctx, b.String())
		var raw map[string]*struct {
			Comments struct {
				TotalCount int       `json:"totalCount"`
				Nodes      []Comment `json:"nodes"`
			} `json:"comments"`
		}
		if err == nil {
			err = json.Unmarshal(data, &raw)
		}
		if err != nil {
			s.logf("reading %d long thread(s) whole: %v (the last known comments of ours stay)", len(need), err)
		} else {
			for i, w := range need {
				t := raw[fmt.Sprintf("t%d", i)]
				if t == nil {
					continue
				}
				mine := map[string]CachedComment{}
				for id, c := range cached(t.Comments.Nodes) {
					if strings.EqualFold(c.Author, s.p.Ours) {
						mine[id] = c
					}
				}
				if len(mine) == 0 {
					mine = nil
				}
				if w.item.e.OursThreads == nil {
					w.item.e.OursThreads = map[string]OursThread{}
				}
				partial := t.Comments.TotalCount > len(t.Comments.Nodes)
				w.item.e.OursThreads[w.id] = OursThread{N: w.n, Comments: mine, Partial: partial}
				if partial {
					s.logf("%s: thread %s: %d comments, the first %d read whole (gh.threads.%s.partial)", w.item.k, w.id, t.Comments.TotalCount, len(t.Comments.Nodes), w.id)
				}
			}
		}
	}
	for i := range items {
		it := &items[i]
		for id := range it.e.OursThreads {
			if _, ok := it.g.Threads[id]; !ok {
				delete(it.e.OursThreads, id) // the thread is gone (or past the 50 read)
			}
		}
		if len(it.e.OursThreads) == 0 {
			it.e.OursThreads = nil
			continue
		}
		threads := make(map[string]Thread, len(it.g.Threads)) // a copy: the read's map stays GitHub's
		for id, t := range it.g.Threads {
			threads[id] = t
		}
		for id, c := range it.e.OursThreads {
			t := threads[id]
			merged := make(map[string]CachedComment, len(t.Comments)+len(c.Comments))
			for cid, cc := range c.Comments {
				merged[cid] = cc
			}
			for cid, cc := range t.Comments {
				merged[cid] = cc // the newest read is fresher
			}
			if len(merged) == 0 {
				merged = nil
			}
			t.Comments, t.Partial = merged, c.Partial
			threads[id] = t
		}
		it.g.Threads = threads
	}
}

// dropOldest removes the comments of *cs which() picks, oldest first, until
// fits(); *cs becomes a copy first (the caller's map is GitHub's read), so
// fits() measures each removal.
func dropOldest(cs *map[string]CachedComment, which func(CachedComment) bool, fits func() bool) {
	if len(*cs) == 0 || fits() {
		return
	}
	orig := *cs
	out := make(map[string]CachedComment, len(orig))
	var ids []string
	for id, c := range orig {
		out[id] = c
		if which(c) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := orig[ids[i]], orig[ids[j]]
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt < b.CreatedAt
		}
		return ids[i] < ids[j]
	})
	*cs = out
	for _, id := range ids {
		if fits() {
			break
		}
		delete(out, id)
	}
	if len(out) == 0 {
		*cs = nil
	}
}

// dropThreadComments removes the thread comments which() picks, oldest first
// across every thread, until fits().
func dropThreadComments(g *GH, which func(CachedComment) bool, fits func() bool) {
	if fits() {
		return
	}
	type at struct{ thread, id, created string }
	var all []at
	threads := make(map[string]Thread, len(g.Threads))
	for tid, t := range g.Threads {
		cs := make(map[string]CachedComment, len(t.Comments))
		for id, c := range t.Comments {
			cs[id] = c
			if which(c) {
				all = append(all, at{tid, id, c.CreatedAt})
			}
		}
		t.Comments = cs
		threads[tid] = t
	}
	g.Threads = threads
	sort.Slice(all, func(i, j int) bool {
		if all[i].created != all[j].created {
			return all[i].created < all[j].created
		}
		return all[i].thread+all[i].id < all[j].thread+all[j].id
	})
	for _, x := range all {
		if fits() {
			break
		}
		delete(g.Threads[x.thread].Comments, x.id)
	}
	for tid, t := range g.Threads {
		if len(t.Comments) == 0 {
			t.Comments = nil
			g.Threads[tid] = t
		}
	}
}

// MinTrackedPRs: under it, with the slots held by our issues, the register
// carries the issues-crowding alarm (#71y): a create still takes an idle PR's
// slot, but the sprawl of our open issues is seen.
const MinTrackedPRs = 30

// AlarmIssuesCrowding is sync.alarm.issues-crowding.prs on the register.
const AlarmIssuesCrowding = "issues-crowding"

// AlarmExplicitWaiting is sync.alarm.explicit-waiting.<entity key> on the
// register (#71z): an entity an explicit rule asks for found no slot.
const AlarmExplicitWaiting = "explicit-waiting"

// MaxIdle bounds State.Idle: past it the longest-idle entries are forgotten
// (such a PR comes back as a new one at the next search).
const MaxIdle = 200

// IdlePR is one PR retired for a waiting create (#71y): the updatedAt and
// head it was retired at; it comes back when either moves.
type IdlePR struct {
	UpdatedAt string    `json:"updated_at,omitempty"`
	Head      string    `json:"head,omitempty"`
	At        time.Time `json:"at"`
}

// IdleIssue is an issue of ours archived for a PR of ours (#71gg D1): its
// form archived whole (praxis and cache on it; runtime.archived_children keeps it until
// its lease ends), its index line here with the mark it was archived at.
// Back: it moved; its form is unarchived and it is tracked again once live.
// A record from before D1 has no Entity: its praxis and render bookkeeping
// are here (the migration enrols it again at once and writes its praxis into
// its new form).
type IdleIssue struct {
	Ref       Ref       `json:"ref"`
	UpdatedAt string    `json:"updated_at,omitempty"`
	Comments  int       `json:"comments,omitempty"`
	At        time.Time `json:"at"`
	Entity    *Entity   `json:"entity,omitempty"`
	Back      bool      `json:"back,omitempty"`
	// From before #71gg D1 (the migration; gone in D2).
	Praxis      json.RawMessage `json:"praxis,omitempty"`
	PraxisBody  string          `json:"praxis_body,omitempty"`
	PraxisSeen  string          `json:"praxis_seen,omitempty"`
	PraxisTitle string          `json:"praxis_title,omitempty"`
	Render      int             `json:"render,omitempty"`
}

// IdleIssueMargin is the state headroom the register alarms under
// (state-headroom, #71gg): with D1 the state is an index, so this is a guard.
const IdleIssueMargin = 2 * 1024

// AlarmCacheLost is sync.alarm.cache-lost.cache on an entity form (#71gg D1):
// its form's cache was not the one written.
const AlarmCacheLost = "cache-lost"

// AlarmStateHeadroom is sync.alarm.state-headroom.state on the register.
const AlarmStateHeadroom = "state-headroom"

// NotFoundAfter is how many reads in a row must answer NOT_FOUND for an entity
// GitHub has answered before before it is dropped and its form retired (#124
// review N2: the critic source's prGoneAfter streak; a form may carry praxis
// minted once).
const NotFoundAfter = 3

// notFoundKept counts a NOT_FOUND on an entity GitHub has answered before
// and keeps it until the streak reaches NotFoundAfter. One never answered
// (no mark yet, so no form to lose) is dropped at once.
func notFoundKept(e *Entity, k string, logf func(string, ...any)) bool {
	if e == nil || e.MarkAt.IsZero() {
		return false
	}
	e.NotFound++
	if e.NotFound < NotFoundAfter {
		logf("%s: not found (%d of %d in a row): kept, read again next round", k, e.NotFound, NotFoundAfter)
		return true
	}
	return false
}

// AlarmUnresolved is sync.alarm.unresolved.<child key> on the register: a
// number a rule lists that GitHub has no issue or pull request for (#124).
const AlarmUnresolved = "unresolved"

// eitherKey is the aliasErrs key of an explicit number's issueOrPullRequest
// alias (#124); parseEitherKey reads it back.
func eitherKey(repo string, n int) string { return fmt.Sprintf("either\x00%s\x00%d", repo, n) }

func parseEitherKey(k string) (string, int, bool) {
	parts := strings.Split(k, "\x00")
	if len(parts) != 3 || parts[0] != "either" {
		return "", 0, false
	}
	var n int
	if _, err := fmt.Sscanf(parts[2], "%d", &n); err != nil {
		return "", 0, false
	}
	return parts[1], n, true
}

// resolveListed tracks a listed number under what GitHub says it is (#124): a
// PR a rule lists among its issues becomes a PR entity (and the other way),
// so the deep read asks it as what it is.
func resolveListed(ents map[string]*Entity, explicit map[string]int, repo string, n int, k string, logf func(string, ...any)) {
	other := IssueKey(repo, n)
	kind := ""
	if k == other {
		other, kind = ChildKey(repo, n), KindIssue
	}
	e := ents[other]
	rule, listed := explicit[other]
	if e == nil || !listed {
		return
	}
	delete(ents, other)
	delete(explicit, other)
	if ents[k] == nil {
		e.Kind = kind
		ents[k] = e
	}
	if _, ok := explicit[k]; !ok {
		explicit[k] = rule
	}
	logf("%s: rules[%d] lists #%d as the other kind: GitHub has it as %s; tracked as %s", other, rule, n, k, k)
}

// idleSince is when a PR last changed as the cache saw it: its last deep read
// whose form was written, else when it was first tracked.
func idleSince(e *Entity) time.Time {
	if e.DeepAt.After(e.Since) {
		return e.DeepAt
	}
	return e.Since
}

// idleBack settles this round's search hits of the idle PRs: one that has not
// moved stays out (its entity, made by the search, is dropped); one whose
// updatedAt or head moved, or that a label, title tag or explicit number now
// holds, is returning (a new PR this round, admitted first). A complete
// search that no longer finds an idle PR forgets it.
func idleBack(st *State, ents map[string]*Entity, marks map[string]Mark, by map[string]map[string]bool, mine map[string]bool,
	explicit map[string]int, complete bool, now time.Time, logf func(string, ...any)) map[string]bool {
	returning := map[string]bool{}
	for k, ip := range st.Idle {
		m, seen := marks[k]
		switch {
		case !seen || ents[k] == nil:
			if complete {
				delete(st.Idle, k) // closed, merged or no longer matched: nothing to come back
			}
		case m.UpdatedAt != ip.UpdatedAt || m.Head != ip.Head:
			returning[k] = true
			logf("%s: idle PR moved (updated %s): back", k, m.UpdatedAt)
		default:
			_, isExplicit := explicit[k]
			if by[k][ByLabel] || by[k][ByTitle] || isExplicit {
				returning[k] = true
				logf("%s: idle PR now held by a label, title tag or number: back", k)
				continue
			}
			if mine[k] {
				// #71gg: a PR of ours (parked by #71y before it never could be)
				// comes back unmoved; at the cap it takes an idle issue's slot.
				returning[k] = true
				logf("%s: idle PR of ours: back", k)
				continue
			}
			delete(ents, k) // unmoved: stays out
		}
	}
	return returning
}

// idleCandidates are the held PRs a waiting create may retire, idle the
// longest first: only an author search holds it, it is open, not ours, not
// back from idle this round, and nothing is open on it (a pending write, a
// redo, an alarm or conflict, a comment create, a want on its form).
func idleCandidates(p Pass, ents map[string]*Entity, withForm []string, ours map[string]Ref, returning, mineNow map[string]bool) []string {
	var out []string
	for _, k := range withForm {
		e := ents[k]
		if _, mine := ours[k]; mine || e == nil || e.cold || e.Kind == KindIssue || !e.AuthorOnly || e.Mine || mineNow[k] || !e.EndedAt.IsZero() || e.ended() || returning[k] {
			continue
		}
		if e.Pend != nil || e.Redo || len(e.Alarms) > 0 || len(e.Conflicts) > 0 || len(e.CommentNew) > 0 {
			continue
		}
		if owned, ok := p.Owned[k]; ok {
			fv := readForm(owned)
			if len(fv.want.New) > 0 || openWant(fv.want.raw) || (fv.gh != nil && e.Base != nil && pending(fv.gh, e.Base)) {
				continue
			}
		}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := idleSince(ents[out[i]]), idleSince(ents[out[j]])
		if !a.Equal(b) {
			return a.Before(b)
		}
		return ents[out[i]].N < ents[out[j]].N
	})
	return out
}

// openWant: the form's want key asks for anything at all (any non-empty
// leaf; an empty leftover object asks for nothing).
func openWant(raw json.RawMessage) bool {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return false
	}
	var asks func(any) bool
	asks = func(x any) bool {
		switch t := x.(type) {
		case nil:
			return false
		case map[string]any:
			for _, c := range t {
				if asks(c) {
					return true
				}
			}
			return false
		case []any:
			for _, c := range t {
				if asks(c) {
					return true
				}
			}
			return false
		case string:
			return t != ""
		default:
			return true
		}
	}
	return asks(v)
}

// trimIdle keeps the MaxIdle most recently idled PRs.
func trimIdle(idle map[string]IdlePR) {
	if len(idle) <= MaxIdle {
		return
	}
	keys := make([]string, 0, len(idle))
	for k := range idle {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return idle[keys[i]].At.Before(idle[keys[j]].At) })
	for _, k := range keys[:len(keys)-MaxIdle] {
		delete(idle, k)
	}
}

// trackOf is the register's index of the tracked entities.
func trackOf(ents map[string]*Entity) map[string]Track {
	out := map[string]Track{}
	for k, e := range ents {
		st := e.State
		if !e.EndedAt.IsZero() && !e.ended() {
			st = "UNTRACKED"
		}
		out[fmt.Sprintf("%s#%d", e.Repo, e.N)] = Track{Form: k, Rule: e.Rule, Tier: e.Tier, Since: e.Since.Format(time.RFC3339), State: st}
	}
	return out
}

func hasKey(m map[string]json.RawMessage, k string) bool { _, ok := m[k]; return ok }

// MaxIdleIssues bounds State.IdleIssues (#71gg review I2): past it no issue
// is archived idle.
const MaxIdleIssues = 50

// IdleLeaseWarn is how long before its archived form's lease ends an idle
// issue of ours alarms (#71gg D1, strategist 12-03): its praxis goes with the
// form, so the alarm comes first.
const IdleLeaseWarn = 12 * time.Hour

// AlarmIdleLease is sync.alarm.idle-lease.<key> on the register (#71gg D1):
// an idle issue of ours whose archived form lapses soon, or has lapsed.
const AlarmIdleLease = "idle-lease"

// evictIdleIssues archives up to need issues of ours for the PRs of ours the
// cap leaves out (#71gg; D1: archived whole, kept by the core until its lease
// ends, never copied), idle the longest first: an issue the cache holds a
// form for, open, nothing open on it (a pending write, a redo, an alarm, an
// over-bound episode, a conflict, a comment create, a want, a gh edit not yet
// written). Each leaves ents for State.IdleIssues with its index line; its
// cache goes to its form in this round's write ahead of the archive (idled).
// It returns the keys archived (out of ents, retire set; OurIssues drops them
// at the round's end).
func evictIdleIssues(p Pass, st *State, ents map[string]*Entity, marks map[string]Mark, explicit map[string]int, need int, retire map[string]bool, idled map[string]*Entity, forPRs []string, now time.Time, logf func(string, ...any)) (out []string) {
	var cands []string
	for k, ref := range st.OurIssues {
		e := ents[k]
		if e == nil || e.cold || !ref.Issue || e.Kind != KindIssue || !hasForm(p, k, e) || !e.EndedAt.IsZero() || e.ended() {
			continue
		}
		if _, held := p.Children[k]; !held {
			continue // only a form the core holds can be archived whole
		}
		if st.IdleIssues[k] != nil {
			continue // back from idle this round
		}
		if _, named := explicit[k]; named {
			continue // an explicit rule asks for it by number (review I4)
		}
		if m, read := marks[k]; read && (m.UpdatedAt != e.Mark.UpdatedAt || m.Comments != e.Mark.Comments) {
			continue // it moved this round: not idle (review I1)
		}
		if e.Pend != nil || e.Redo || len(e.Alarms) > 0 || len(e.Over) > 0 || len(e.Conflicts) > 0 || len(e.CommentNew) > 0 {
			continue
		}
		owned, ok := p.Owned[k]
		if !ok {
			continue // not read this round: what is open on it is not known
		}
		fv := readForm(owned)
		if len(fv.want.New) > 0 || openWant(fv.want.raw) || fv.bad != nil || (fv.gh != nil && e.Base != nil && pending(fv.gh, e.Base)) {
			continue
		}
		if hasPraxis(fv.praxisRaw) && (hash12(string(fv.praxisRaw)) != e.PraxisSeen || e.Render < RenderEpoch) {
			continue // its praxis moved or is not yet rendered: a title/body write is due (review B2)
		}
		cands = append(cands, k)
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := idleSince(ents[cands[i]]), idleSince(ents[cands[j]])
		if !a.Equal(b) {
			return a.Before(b)
		}
		return ents[cands[i]].N < ents[cands[j]].N
	})
	for _, k := range cands {
		if len(out) == need || len(st.IdleIssues) >= MaxIdleIssues {
			break
		}
		e := ents[k]
		if st.IdleIssues == nil {
			st.IdleIssues = map[string]*IdleIssue{}
		}
		st.IdleIssues[k] = &IdleIssue{Ref: st.OurIssues[k], UpdatedAt: e.Mark.UpdatedAt, Comments: e.Mark.Comments, At: now, Entity: e}
		idled[k] = e
		delete(ents, k)
		retire[k] = true
		logf("%s: issue of ours idle since %s: archived for %s (back when it moves)", k, idleSince(e).UTC().Format(time.RFC3339), forPRs[len(out)])
		out = append(out, k)
	}
	return out
}

// idleIssuesBack settles this round's marks of the idle issues of ours
// (#71gg): one deleted, closed or transferred is forgotten; one whose
// updatedAt or comment count moved is ours again (Back): its index line goes
// back into ents to take a slot, and the round unarchives its form
// (unarchiveBacks). A record from before #71gg D1 (its praxis in the state,
// its form not kept) is back at once: the migration (its praxis is written
// once into the form it mints, restoreIdleIssues).
func idleIssuesBack(st *State, ents map[string]*Entity, marks map[string]Mark, missing map[string]bool, now time.Time, logf func(string, ...any)) {
	for k, ii := range st.IdleIssues {
		if ii.Back {
			if ents[k] == nil {
				ii.Back = false // came back, then left out again before its form was live: idle again
			}
			continue
		}
		if missing[k] {
			delete(st.IdleIssues, k)
			continue
		}
		m, ok := marks[k]
		legacy := ii.Entity == nil
		switch {
		case ok && m.State != "" && m.State != "OPEN":
			delete(st.IdleIssues, k)
			logf("%s: idle issue of ours %s: forgotten", k, strings.ToLower(m.State))
		case legacy || (ok && (m.UpdatedAt != ii.UpdatedAt || m.Comments != ii.Comments)):
			if st.OurIssues == nil {
				st.OurIssues = map[string]Ref{}
			}
			st.OurIssues[k] = ii.Ref
			if legacy {
				ents[k] = &Entity{Kind: KindIssue, Repo: ii.Ref.Repo, N: ii.Ref.N, Tier: "hot", Since: now, Seen: now, State: m.State, MarkAt: now,
					PraxisBody: ii.PraxisBody, PraxisSeen: ii.PraxisSeen, PraxisTitle: ii.PraxisTitle, Render: ii.Render}
				logf("%s: idle issue of ours from before #71gg D1: enrolled again (its praxis written once into its new form)", k)
			} else {
				c := *ii.Entity
				c.Redo, c.MarkAt = true, now
				c.Digest = "" // no form held yet: it takes a slot as a fresh issue of ours (its cache is on the archived form)
				ents[k] = &c
				logf("%s: idle issue of ours moved (updated %s): back", k, m.UpdatedAt)
			}
			ii.Back = true
		}
	}
}

// unarchiveBacks unarchives the form of each issue of ours back from idle
// that the cap admitted (#71gg D1): it leaves ents for this round (its form is
// not live yet: nothing to read or write) and is tracked again from its index
// line once the core holds the form. An archived form the core no longer
// keeps (its lease ended) is a loss, alarmed: the issue is tracked again with
// a new form. The idle records still archived alarm IdleLeaseWarn before
// their lease ends.
func unarchiveBacks(p Pass, st *State, ents map[string]*Entity, idled map[string]*Entity, alarm func(key, detail string), now time.Time, logf func(string, ...any)) (out []plugin.FormWrite) {
	for _, k := range slices.Sorted(maps.Keys(st.IdleIssues)) {
		ii := st.IdleIssues[k]
		if idled[k] != nil {
			continue // archived this round: the core keeps it once the reply lands
		}
		a, kept := p.Archived[k]
		_, held := p.Children[k]
		switch {
		case ii.Entity == nil:
			// from before D1: minted with its praxis (restoreIdleIssues)
		case ii.Back && ents[k] != nil:
			if held {
				continue
			}
			if !kept {
				alarm(k, fmt.Sprintf("issue of ours %d came back from idle, but its archived form lapsed: its praxis is lost; tracked again with a new form", ii.Ref.N))
				e := ents[k]
				e.CacheHash = "" // a new form: nothing of its old cache
				delete(st.IdleIssues, k)
				continue
			}
			delete(ents, k)
			out = append(out, plugin.FormWrite{Key: k, Unarchive: true})
			logf("%s: unarchived (back from idle): tracked again once its form is live", k)
		case !kept && held:
			// its archive did not land (a write before it was kept back): the
			// form is still live, archived again this round (retire, keep)
		case !kept:
			alarm(k, fmt.Sprintf("idle issue of ours %d: its archived form lapsed with its praxis; forgotten (found again as ours if it moves)", ii.Ref.N))
			delete(st.IdleIssues, k)
		case a.Until.Sub(now) < IdleLeaseWarn:
			alarm(k, fmt.Sprintf("idle issue of ours %d: its archived form (and its praxis) lapses at %s; comment on the issue to bring it back, close it, or free a slot", ii.Ref.N, a.Until.UTC().Format(time.RFC3339)))
		}
	}
	return out
}

// restoreIdleIssues writes the praxis of each issue of ours enrolled again
// from a record from before #71gg D1 into its new form, once (byte for byte,
// absent on the form as read): folded into the write that mints the form,
// else (minted without it) its own write. The record holds the only copy of
// that praxis: it goes only once the form as the core reads it carries praxis
// (review B1), or, with no praxis to restore, once the form is minted. The
// migration of D1; gone in D2.
func restoreIdleIssues(p Pass, st *State, forms []plugin.FormWrite, alarm func(key, detail string)) []plugin.FormWrite {
	for k, ii := range st.IdleIssues {
		if !ii.Back || ii.Entity != nil {
			continue
		}
		owned, read := p.Owned[k]
		_, held := p.Children[k]
		switch {
		case read && hasKey(owned, "praxis"):
			delete(st.IdleIssues, k) // landed, or a seat set it ({} or null too): the seat's (review r2 B1)
			continue
		case len(ii.Praxis) == 0:
			if held {
				delete(st.IdleIssues, k)
			}
			continue
		}
		folded := false
		for i := range forms {
			if forms[i].Key != k || forms[i].Retire || forms[i].Unarchive {
				continue
			}
			if forms[i].Set == nil {
				forms[i].Set = map[string]json.RawMessage{}
			}
			forms[i].Set["praxis"] = ii.Praxis
			forms[i].ExpectAbsent = append(forms[i].ExpectAbsent, "praxis")
			folded = true
			break
		}
		if !folded && held && read {
			// Minted without it: praxis is set only by the write that mints a
			// form (the core refuses it after), so the record keeps the only
			// copy and says so.
			alarm(k, fmt.Sprintf("issue of ours %d came back from idle with a form minted without its praxis; the praxis is kept in the cache's state (idle_issues) until a seat sets it", ii.Ref.N))
		}
	}
	return forms
}

// MaxThreadBytes bounds the review threads one PR's later pages add in a round (#116): well past a real PR (100
// threads past the first page with three ~1 KB comments each are ~300 KB), so the bound is a guard against a runaway,
// not a cut a busy PR meets every round (review r2 B1: at 64 KB such a PR read 'threads truncated' forever). What a
// form keeps is bounded apart, by MaxForm's trim.
var MaxThreadBytes = 1024 * 1024

// MaxPageAliasesPerRound bounds the later-page queries of one round, over every batch (#116 budget, strategist
// ruling 12-02: ebac under 250 GraphQL points an hour): one page is 50 threads x 3 comments = 2 points, so a round
// spends at most 16 points on later pages (8 pages: raised from 4 on a one-hour reading of the spend, 12-02).
var MaxPageAliasesPerRound = 8

// pageThreads reads the later review-thread pages of the PRs whose deep read left threads unread (#116),
// DEPTH-FIRST: the round's page budget goes to the truncated PR waiting longest (Entity.ThreadsWait), page after
// page until it is whole, then the next; so any PR whose later pages fit one round's budget ends whole in its turn
// and a newly truncated PR never starves an older one (review r3 B1c). A PR needing more later pages than a whole
// round's budget is named and not paged (readers fail closed); so is one stopped by MaxThreadBytes. A PR left
// waiting (budget spent, a failed page) is read deep again next round. Its threads_total stays above what was read
// whenever threads remain unread.
func pageThreads(ctx context.Context, gh GitHub, items []deepItem, budget *int, now time.Time, logf func(string, ...any)) {
	type want struct {
		it    *deepItem
		cur   string
		added int
	}
	var ws []*want
	incomplete := map[*deepItem]bool{}
	for i := range items {
		it := &items[i]
		if it.issue || it.pr == nil || it.pr.ID == "" {
			continue
		}
		t := it.pr.Threads
		if t.TotalCount <= len(t.Nodes) || !t.PageInfo.HasNext || t.PageInfo.End == "" {
			continue
		}
		incomplete[it] = true
		if need := (t.TotalCount - len(t.Nodes) + ThreadPage - 1) / ThreadPage; need > MaxPageAliasesPerRound {
			logf("%s: %d review threads need %d later pages, past the round's %d: not paged", it.k, t.TotalCount, need, MaxPageAliasesPerRound)
			continue
		}
		ws = append(ws, &want{it: it, cur: t.PageInfo.End})
	}
	waitOf := func(w *want) time.Time {
		if w.it.e.ThreadsWait.IsZero() {
			return now // newly truncated: behind every PR already waiting
		}
		return w.it.e.ThreadsWait
	}
	sort.SliceStable(ws, func(i, j int) bool {
		a, b := waitOf(ws[i]), waitOf(ws[j])
		if !a.Equal(b) {
			return a.Before(b)
		}
		return ws[i].it.e.N < ws[j].it.e.N
	})
	paged := map[*deepItem]bool{}
	left := 0
	for _, w := range ws {
		for *budget > 0 {
			*budget--
			q := fmt.Sprintf("{ rt0: node(id:%q){... on PullRequest{reviewThreads(first:%d,after:%q){totalCount pageInfo{hasNextPage endCursor} nodes{%s}}}}}",
				w.it.pr.ID, ThreadPage, w.cur, threadSel)
			data, errs, err := gh.GraphQLPartial(ctx, q)
			var raw map[string]json.RawMessage
			if err == nil {
				if derr := json.Unmarshal(data, &raw); derr != nil {
					err = fmt.Errorf("decode: %v", derr)
				}
			}
			var node struct {
				Threads Threads `json:"reviewThreads"`
			}
			v := raw["rt0"]
			if err == nil && (len(errs) > 0 || len(v) == 0 || string(v) == "null" || json.Unmarshal(v, &node) != nil) {
				err = fmt.Errorf("the page alias failed")
			}
			if err != nil {
				logf("%s: review-thread page: %v (read again next round)", w.it.k, err)
				w.it.again = true // review r1 B3: read deep again next round
				break
			}
			if node.Threads.TotalCount > w.it.pr.Threads.TotalCount {
				w.it.pr.Threads.TotalCount = node.Threads.TotalCount // review r1 B2: a thread born while paging
			}
			full := false
			for _, th := range node.Threads.Nodes { // review r1 B1: per thread, the part of a page that fits stays
				n := len(mustJSONBytes(th))
				if w.added+n > MaxThreadBytes {
					full = true
					break
				}
				w.added += n
				w.it.pr.Threads.Nodes = append(w.it.pr.Threads.Nodes, th)
				paged[w.it] = true
			}
			if full {
				logf("%s: review threads past %d B of later pages: not read further", w.it.k, MaxThreadBytes)
				break
			}
			if node.Threads.PageInfo.HasNext && node.Threads.PageInfo.End != "" {
				w.cur = node.Threads.PageInfo.End
				continue
			}
			delete(incomplete, w.it) // read to the end
			break
		}
		if incomplete[w.it] && !w.it.again && *budget <= 0 && w.added < MaxThreadBytes {
			w.it.again = true // the round's page budget is spent: read again next round, its turn kept
			left++
		}
	}
	if left > 0 {
		logf("review-thread pages: the round's %d page(s) spent: %d PR(s) read again next round", MaxPageAliasesPerRound, left)
	}
	for _, w := range ws {
		if incomplete[w.it] {
			if w.it.e.ThreadsWait.IsZero() {
				w.it.e.ThreadsWait = now
			}
		} else {
			w.it.e.ThreadsWait = time.Time{}
		}
	}
	for it := range incomplete {
		// Review r1 B2: stopped with threads unread: the total stays above what was read, so readers fail closed.
		if t := &it.pr.Threads; t.TotalCount <= len(t.Nodes) {
			t.TotalCount = len(t.Nodes) + 1
		}
		paged[it] = true
	}
	for i := range items {
		it := &items[i]
		if paged[it] {
			it.g = GHOf(it.pr)
		}
		if !it.issue && it.pr != nil && it.pr.Threads.TotalCount > len(it.pr.Threads.Nodes) {
			logf("%s: review threads truncated: %d of %d read", it.k, len(it.pr.Threads.Nodes), it.pr.Threads.TotalCount)
		}
	}
}

func mustJSONBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
