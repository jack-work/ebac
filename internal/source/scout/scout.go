// Package scout is the GitHub scout (source github-scout, served by ebac-gh):
// one slim entry per relevant PR and issue of a few authors in one repo,
// written as keys pr:<n> and issue:<n> on the scout's own role form, only
// when the entry changes (board-sync v2, S1); and, on merge or close, the
// PR's final entry as a record in the inputs form's ledger outbox, the entry
// kept Keep after it closed and then removed (S2); a material change on an
// issue (body, checklist, labels, state, a human comment; never an edit
// confined to the sync's <!-- plan-sync --> blocks, never a bot) pings the owner role of each open PR whose body links it,
// one line, RECORDED on the form (quiet_pings), never pinged: a seat is woken only by a PR of its own on main
// turning CONFLICTING or BLOCKED (Builder wake noise, ebac-leader 2026-11-17).
//
// Every pass is a catch-up, never a full pull:
//  1. ONE GraphQL call: one aliased search per author for PRs and issues
//     updated at or after the cursor, facts inline (a quiet pass is this
//     call and nothing else);
//  2. one alias batch re-reading only the tracked open PRs whose band jobs or
//     owner marks changed, or that were still settling (checks, mergeability)
//     and whose head moved by the git refs (ls-refs, no quota) or that were
//     last read SettleEvery ago (CI completion does not always bump updatedAt);
//  3. the band hub's jobs (metadata reader) for the tracked heads.
//
// The scout never writes GitHub. The board is read only for the owner marks
// the merge checklist reads.
package scout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gluck/ebac/internal/mergecheck"
	"github.com/gluck/ebac/internal/model"
	"github.com/gluck/ebac/internal/plugin"
	"github.com/gluck/ebac/internal/relevance"
)

// Batch is how many nodes one light GraphQL query reads (an issue batch).
const Batch = 50

// SearchPage is how many PRs or issues one alias of the search, or one PR
// re-read batch, asks at most: each carries files, threads, checks and
// comments, and a full re-read at 50 a page ran into GitHub's "Resource
// limits for this query exceeded" (2026-11-12). A query refused for its
// weight is asked again at half the page, down to MinPage.
const (
	SearchPage = 25
	MinPage    = 3
)

// tooHeavy says whether GitHub refused a query for its weight (resource limits, a timeout).
func tooHeavy(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "resource limits") || strings.Contains(s, "timeout") || strings.Contains(s, "timed out")
}

// CursorSkew re-reads this much before the last pass: the search index lags.
const CursorSkew = 2 * time.Minute

// JobsWindow is how far back the band hub is read for jobs on tracked heads.
const JobsWindow = 72 * time.Hour

// SchemaVersion is the shape of the entries this code writes. A state written
// under another one (a code upgrade that changed the entries) re-reads every
// tracked PR and issue once and rewrites every entry, as a filter change does.
// Bump it with any change to PREntry or IssueEntry, or to what a value means
// (7: ms follows rule.merge_ready).
const SchemaVersion = 7

// KeepClosed is the least an entry stays after its PR merged or closed (and,
// for a PR, until its ledger record is acked), or its issue closed (S2).
const KeepClosed = 24 * time.Hour

// KeepClaimClosed is how long a merged or closed claim stays (its last
// status seen by the maintainer for a few passes).
const KeepClaimClosed = 2 * time.Hour

// MaxTitle caps an entry's title, MaxCheckName a failing check's name (the
// form's budget: live, 2026-11-12, titles past 70 characters were 9.8 KB).
const (
	MaxTitle     = 70
	MaxCheckName = 40
)

var checkSuffixRE = regexp.MustCompile(`\s*\([^()]*\)\s*$`)

// checkName is a failing check's name without its parenthesised suffix, at most MaxCheckName characters.
func checkName(n string) string {
	if s := checkSuffixRE.ReplaceAllString(n, ""); s != "" {
		n = s
	}
	return clip(n, MaxCheckName)
}

// filesBy says whether a PR by author may carry fs: one of FilesAuthor, else
// the first of Authors (ours: a UserQ PR under one of our tags is not ours).
func filesBy(w model.ScoutWatch, author string) bool {
	by := w.FilesAuthor
	if len(by) == 0 && len(w.Authors) > 0 {
		by = w.Authors[:1]
	}
	for _, a := range by {
		if strings.EqualFold(a, author) {
			return true
		}
	}
	return false
}

// clip cuts s to at most max characters, a cut one ending "~".
func clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "~"
}

// MaxFiles caps the changed files an entry carries (fs, a claim's files).
const MaxFiles = 50

// The form's size: figaro's FormStateBudget is 192 KB for the whole form,
// and the entries and this state share it. Past FormCapBytes the oldest merged or
// closed entries go first (a PR's only once its ledger record is sent); if
// that is not enough, new entries wait (Held) and the warn role is pinged
// once. FormOverhead is the rest of the form (critic, harness, keys).
const (
	FormCapBytes = 150 << 10
	FormOverhead = 4 << 10
	budgetSlack  = 256
)

// MissingRetry is how long a linked number that did not read as an issue
// waits before it is tried again.
const MissingRetry = time.Hour

// MaxFilePages bounds one PR's file listing (100 files a page).
const MaxFilePages = 30

// MaxQuiet bounds quiet_pings: the newest owner notes that were recorded instead of pinged.
const MaxQuiet = 12

// Quiet is an owner note recorded on the form instead of pinged.
type Quiet struct {
	At   string `json:"at"`
	To   string `json:"to"`
	Text string `json:"text"`
}

// GitHub is what a pass needs from the forge: one GraphQL query per call.
type GitHub interface {
	GraphQL(ctx context.Context, query string) (json.RawMessage, error)
}

// HubJob is one band-hub job as the metadata view shows it.
type HubJob struct {
	ID      int64  `json:"id"`
	Queue   string `json:"queue"`
	State   string `json:"state"`
	Updated int64  `json:"updated"`
	Payload struct {
		Params map[string]json.RawMessage `json:"params"`
	} `json:"payload"`
	Result struct {
		OK               *bool           `json:"ok"`
		Verdict          string          `json:"verdict"`
		PassByDescendant json.RawMessage `json:"pass_by_descendant"`
		CancelledBy      json.RawMessage `json:"cancelled_by"`
	} `json:"result"`
}

func (j HubJob) param(k string) string {
	var s string
	if json.Unmarshal(j.Payload.Params[k], &s) == nil {
		return s
	}
	return ""
}

// Hub is the band hub as a metadata reader sees it.
type Hub interface {
	// Jobs are the jobs updated since a time, newest first.
	Jobs(ctx context.Context, since time.Time) ([]HubJob, error)
	// Tests is a finished test job's count (GET /jobs/<id>/tests, key
	// tests_run); ok false while the hub does not answer it (unknown, never
	// a pass).
	Tests(ctx context.Context, id int64) (Counts, error)
}

// The entries are read by every studier of the scout's form (maintainer,
// Builder, Assistant) and the whole form sits under figaro's FormStateBudget,
// so their keys are short and empty values are left out. Times are unix
// seconds. The key map (dashboard-maintainer read list, 2026-11-11, plus the
// board-sync v2 brief's list):
//
//	pr:<n>    a author, t title, s state (OPEN MERGED CLOSED), d draft (1),
//	          h head8, b base (absent: main), c checks {r rollup, p pass,
//	          f fail, w pending, x failing names}, ar architect / lk user-h2 /
//	          au automaton {v verdict, h head8 read (absent: h), at (ar only)},
//	          th open threads, mg mergeable, ms merge_state (merged closed draft
//	          unknown ready "waiting: <step>" "blocked: architect RC at <h8>";
//	          mergecheck, rule.merge_ready), u updated, m merged, cl closed
//	          without merging, cr created,
//	          rd ready for review (absent and not d: cr), ln [additions,
//	          deletions], fk files kind (docs tests code), bj band jobs at h
//	          [[job id, queue, verdict, tests_run?, crates_checked?], ...]
//	          (tests_run null when unknown before a known crates_checked)
//	issue:<n> a author, t title, s state (OPEN CLOSED), l labels, u updated, cl closed,
//	          p parent issue, sub sub-issues
//	(every title at most MaxTitle characters, a cut one ending "~"; failing check
//	names without a parenthesised suffix, at most MaxCheckName)

// Verdict is one reviewer's latest verdict and the head it read.
type Verdict struct {
	Verdict string `json:"v"`
	Head    string `json:"h,omitempty"` // 8 hex
	At      int64  `json:"at,omitempty"`
}

// Checks is the checks summary of a PR's head.
type Checks struct {
	Rollup  string   `json:"r"`
	Pass    int      `json:"p,omitempty"`
	Fail    int      `json:"f,omitempty"`
	Pending int      `json:"w,omitempty"`
	Failing []string `json:"x,omitempty"` // at most three names
}

// PREntry is a PR's entry (key pr:<n>).
type PREntry struct {
	Author     string   `json:"a"`
	Title      string   `json:"t"`
	State      string   `json:"s"`
	Draft      int      `json:"d,omitempty"` // 1 when draft
	Head8      string   `json:"h"`
	Base       string   `json:"b,omitempty"` // "" is main
	Checks     Checks   `json:"c"`
	Architect  *Verdict `json:"ar,omitempty"`
	UserH2      *Verdict `json:"lk,omitempty"`
	Automaton  *Verdict `json:"au,omitempty"`
	Threads    int      `json:"th,omitempty"`
	Mergeable  string   `json:"mg"`
	MergeState string   `json:"ms"`
	Updated    int64    `json:"u"`
	Merged     int64    `json:"m,omitempty"`
	Closed     int64    `json:"cl,omitempty"` // closed without merging
	Created    int64    `json:"cr,omitempty"`
	Ready      int64    `json:"rd,omitempty"`
	Lines      [2]int   `json:"ln"`
	FilesKind  string   `json:"fk,omitempty"`
	Band       []Band   `json:"bj,omitempty"`
	// Files are an open PR's changed files by directory, when its title
	// matches the config's files_title (at most MaxFiles).
	Files map[string][]string `json:"fs,omitempty"`
}

// MarshalJSON writes a band job as [id, queue, verdict, tests_run, crates_checked], the trailing unknowns left out
// and an unknown tests_run before a known crates_checked written null.
func (b Band) MarshalJSON() ([]byte, error) {
	a := []any{b.ID, b.Queue, b.Verdict}
	switch {
	case b.Crates != nil:
		var n any
		if b.Tests != nil {
			n = *b.Tests
		}
		a = append(a, n, *b.Crates)
	case b.Tests != nil:
		a = append(a, *b.Tests)
	}
	return json.Marshal(a)
}

// Band is one band job's evidence at the head (h): the newest per queue and
// tests param (evidence; the no-red step reads the check-ni).
type Band struct {
	ID      int64  `json:"i"`
	Queue   string `json:"q"` // without example.
	Verdict string `json:"v,omitempty"`
	Tests   *int   `json:"n,omitempty"` // tests_run, when the hub has counted
	Crates  *int   `json:"k,omitempty"` // a check-ni's crates_checked, when the hub has counted
}

// bandOf is the evidence: the newest job per (queue, tests param) of the fast queues, at most six.
func bandOf(js headJobs) []Band {
	seen := map[string]bool{}
	var out []Band
	for _, j := range js.jobs {
		k := j.Queue + "|" + j.Tests
		if seen[k] || !contains(mergecheck.FastJobs, j.Queue) || len(out) == 6 {
			continue
		}
		seen[k] = true
		b := Band{ID: j.ID, Queue: strings.TrimPrefix(j.Queue, "example."), Verdict: j.Verdict}
		if j.Tests != "" {
			b.Queue += "(" + j.Tests + ")"
		}
		if n, ok := js.tests[j.ID]; ok {
			b.Tests = &n
		}
		b.Crates = j.Crates
		out = append(out, b)
	}
	return out
}

// IssueEntry is an issue's entry (key issue:<n>).
type IssueEntry struct {
	Author  string   `json:"a"`
	Title   string   `json:"t"`
	State   string   `json:"s"`
	Labels  []string `json:"l"`
	Updated int64    `json:"u"`
	Closed  int64    `json:"cl,omitempty"`
	Parent  int      `json:"p,omitempty"`
	Subs    []int    `json:"sub,omitempty"`
}

// IssueDigests are what a material change is measured on (S5): the body
// without its checklist, the checklist (both over the body with every
// plan-sync block stripped), the labels (8-hex digests), and the count of
// recent human comments (not a bot).
type IssueDigests struct {
	Body          string `json:"b"`
	Checklist     string `json:"c"`
	Labels        string `json:"l"`
	HumanComments int    `json:"n,omitempty"`
}

// String is the digests as an entry carries them: body.checklist.labels.humans.
func (d IssueDigests) String() string {
	return fmt.Sprintf("%s.%s.%s.%d", d.Body, d.Checklist, d.Labels, d.HumanComments)
}

// MarshalText and UnmarshalText keep the digests in the state as that string.
func (d IssueDigests) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

func (d *IssueDigests) UnmarshalText(b []byte) error {
	parts := strings.Split(string(b), ".")
	if len(parts) != 4 {
		*d = IssueDigests{}
		return nil
	}
	n, _ := strconv.Atoi(parts[3])
	*d = IssueDigests{Body: parts[0], Checklist: parts[1], Labels: parts[2], HumanComments: n}
	return nil
}

// ClaimEntry is a Praxis claim (key claim:<issue>), its fields named (a new
// family the maintainer projects): the issue, the PR Praxis opened for it, the
// issue's title, that PR's changed files by directory, the claim comment's
// time (unix), and its status (claimed, pr-open, merged, closed).
type ClaimEntry struct {
	Issue  int                 `json:"issue"`
	PR     int                 `json:"pr,omitempty"`
	Title  string              `json:"title"`
	Files  map[string][]string `json:"files,omitempty"`
	At     int64               `json:"at,omitempty"`
	Status string              `json:"status"`
}

// ClaimKey is a claim's role-form key.
func ClaimKey(n int) string { return "claim:" + strconv.Itoa(n) }

// TrackedClaim is what the state keeps per claim.
type TrackedClaim struct {
	Entry string `json:"e"`
	Done  int64  `json:"z,omitempty"` // merged or closed (unix)
	Size  int    `json:"b,omitempty"`
}

// PRKey and IssueKey are the role-form keys of an entry.
func PRKey(n int) string    { return "pr:" + strconv.Itoa(n) }
func IssueKey(n int) string { return "issue:" + strconv.Itoa(n) }

// TrackedPR is what the state keeps per tracked PR between passes, kept small:
// it sits on the same form as the entries.
type TrackedPR struct {
	State     string            `json:"s"`              // OPEN, MERGED, CLOSED
	Head      string            `json:"h,omitempty"`    // 12 hex
	Entry     string            `json:"e"`              // digest of the entry last written
	Inputs    string            `json:"x,omitempty"`    // digest of the band jobs, counts and owner marks the checklist last saw
	Settling  bool              `json:"r,omitempty"`    // checks pending or mergeability unknown: re-read when its head moves or SettleEvery passes
	ReadAt    int64             `json:"ra,omitempty"`   // when its facts were last read (unix)
	Owner     int               `json:"oi,omitempty"`   // its owner rule (S5, 1-based into the config's owners), resolved when last read
	Mergeable string            `json:"mk,omitempty"`   // the last mergeable GitHub settled on (MERGEABLE, CONFLICTING)
	Base      string            `json:"bs,omitempty"`   // its base branch, "" is main (the base-head watch)
	RC        string            `json:"rc,omitempty"`   // the architect RC comment last pinged (its createdAt): one ping per RC
	Trees     map[string]string `json:"tr,omitempty"`   // sha a written verdict names off the head -> its tree (12 hex, "-" none)
	Links     []int             `json:"l,omitempty"`    // issue numbers its body links
	Size      int               `json:"b,omitempty"`    // bytes of its entry on the form
	Held      bool              `json:"held,omitempty"` // new while the form was at its cap: not written yet
	Done      int64             `json:"z,omitempty"`    // merged or closed (unix)
	Outbox    int64             `json:"ot,omitempty"`   // when the ledger record was last sent (unix)
	Record    string            `json:"rh,omitempty"`   // that record's hash, 16 hex
	Acked     bool              `json:"k,omitempty"`    // the maintainer acked that record
	Board     string            `json:"bd,omitempty"`   // digest of the board's pr.<n> state when its facts were last read
}

// TrackedIssue is what the state keeps per tracked issue.
type TrackedIssue struct {
	State     string       `json:"s"`
	Entry     string       `json:"e"`
	Done      int64        `json:"z,omitempty"`  // closed (unix)
	D         IssueDigests `json:"d"`            // as the entry's dg string
	LastHuman int64        `json:"hh,omitempty"` // the newest human comment's time (unix)
	Size      int          `json:"b,omitempty"`
	Held      bool         `json:"held,omitempty"`
}

// State is the plugin's opaque state (critic runtime.scout).
type State struct {
	Cursor  string                `json:"cursor,omitempty"`
	PRs     map[int]*TrackedPR    `json:"prs,omitempty"`
	Issues  map[int]*TrackedIssue `json:"issues,omitempty"`
	Skip    map[int]string        `json:"skip,omitempty"`    // untracked PR -> the head (12 hex) whose files missed the filter
	Missing map[int]int64         `json:"missing,omitempty"` // linked number that is not a readable issue -> when tried (unix)
	Tests   map[int64]int         `json:"tests,omitempty"`   // known test counts by job id (a done job's count never changes)
	Crates  map[int64]int         `json:"crates,omitempty"`  // known check-ni crates checked by job id
	Quiet   []Quiet               `json:"quiet,omitempty"`   // the last MaxQuiet owner notes recorded, not pinged (quiet_pings)
	Warned  bool                  `json:"warned,omitempty"`  // the warn role was pinged: open entries alone are past the cap
	Warning string                `json:"warning,omitempty"` // digest of the warning key last written
	NoSubs  bool                  `json:"nosubs,omitempty"`  // the forge has no sub-issues: they are not asked for
	Filter  string                `json:"filter,omitempty"`
	Schema  int                   `json:"schema,omitempty"`
	Bases   map[string]string     `json:"bh,omitempty"`     // base branch of a tracked open PR -> its head (8 hex) when last read
	Recheck []int                 `json:"rc,omitempty"`     // PRs whose mergeability was UNKNOWN after a base move: asked again
	RCSince string                `json:"rcs,omitempty"`    // the first pass that knew RC pings (RFC 3339): an older RC is recorded, never pinged
	Claims  map[int]*TrackedClaim `json:"claims,omitempty"` // the entry shape (SchemaVersion) every entry on the form was written in  // digest of the repo, authors and relevance filter the cursor was read under
}

// Pass is one round's inputs.
type Pass struct {
	Cap     int      // the form's cap in bytes (0: FormCapBytes)
	OwnKeys []string // the pr:* and issue:* keys on the form now (an untracked one is removed)
	Watch   model.ScoutWatch
	Inputs  map[string]json.RawMessage
	Board   map[string]json.RawMessage
	Now     time.Time
}

// Result is one round's outputs: the role-form keys to set and unset, the
// inputs form's outbox writes.
type Result struct {
	State   State
	Set     map[string]json.RawMessage
	Unset   []string
	Forms   []plugin.FormWrite
	Pings   []plugin.Ping
	GHCalls int
	added   []string // entry keys written for the first time this pass
	Log     []string
}

// matcher is the relevance filter in force for a pass.
type matcher struct {
	f      *relevance.Filter
	labels map[string]bool
}

func (m matcher) all() bool { return m.f.All() && len(m.labels) == 0 }

// quick is a label or title hit.
func (m matcher) quick(title string, labels []string) bool {
	if m.all() || m.f.TitleHit(title) {
		return true
	}
	for _, l := range labels {
		if m.labels[strings.ToLower(l)] {
			return true
		}
	}
	return false
}

// Run is one pass.
func Run(ctx context.Context, gh GitHub, hub Hub, prev State, in Pass) (Result, error) {
	st := prev
	if st.Skip == nil {
		st.Skip = map[int]string{}
	}
	if st.Missing == nil {
		st.Missing = map[int]int64{}
	}
	if st.PRs == nil {
		st.PRs = map[int]*TrackedPR{}
	}
	if st.Issues == nil {
		st.Issues = map[int]*TrackedIssue{}
	}
	if st.Claims == nil {
		st.Claims = map[int]*TrackedClaim{}
	}
	if st.Tests == nil {
		st.Tests = map[int64]int{}
	}
	if st.Crates == nil {
		st.Crates = map[int64]int{}
	}
	res := Result{Set: map[string]json.RawMessage{}}
	logf := func(f string, a ...any) { res.Log = append(res.Log, fmt.Sprintf(f, a...)) }
	call := func(q string) (json.RawMessage, error) {
		res.GHCalls++
		return gh.GraphQL(ctx, q)
	}

	f, err := relevance.Compile(in.Watch.TitleMatch, in.Watch.Paths)
	if err != nil {
		return res, fmt.Errorf("filter: %w", err)
	}
	m := matcher{f: f, labels: map[string]bool{}}
	for _, l := range in.Watch.Labels {
		m.labels[strings.ToLower(l)] = true
	}
	owners, err := compileOwners(in.Watch.Owners)
	if err != nil {
		return res, err
	}
	var filesRE *regexp.Regexp
	if in.Watch.FilesTitle != "" {
		if filesRE, err = regexp.Compile(in.Watch.FilesTitle); err != nil {
			return res, fmt.Errorf("files_title: %w", err)
		}
	}

	// A changed filter (repo, authors, labels, title, paths) re-reads every open item: an untouched PR that the new
	// filter takes in would never come back through updated>=cursor. Its path verdicts were the old filter's.
	cursor := prev.Cursor
	if fd := digest([]any{in.Watch.Repo, in.Watch.Authors, in.Watch.Labels, in.Watch.TitleMatch, in.Watch.Paths,
		in.Watch.ClaimBy, in.Watch.ClaimPhrase, in.Watch.ClaimLabel, in.Watch.FilesTitle, in.Watch.FilesAuthor}); fd != st.Filter {
		if st.Filter != "" {
			logf("filter changed: full re-read of every open PR and issue")
		}
		cursor, st.Filter, st.Skip = "", fd, map[int]string{}
	}
	// A new entry shape: every tracked PR and issue is read again by number (the re-read and the tracked-issue batch)
	// and its entry rewritten (its old-shape digest never matches). Ledger records already sent are not sent again
	// for the reshape alone.
	migrating := st.Schema != SchemaVersion
	if migrating {
		logf("entry schema %d -> %d: re-reading and rewriting every entry", st.Schema, SchemaVersion)
	}

	// 1. the catch-up search: one call, one alias per author.
	start := in.Now.UTC()
	fresh := map[int]PR{}
	freshIssues := map[int]Issue{}
	freshClaims := map[int]ghNode{}
	as := searches(in.Watch, cursor)
	var after map[string]string
	first := SearchPage
	refs := openBases(&st) // the base-head watch rides the first page (conflict.go)
	var baseHeads map[string]string
	for page := 0; page < 40; page++ {
		q := func(subs bool) string {
			if after == nil { // the first page, also when it is asked again smaller
				return withRefs(searchQuery(as, after, subs, first), in.Watch.Repo, refs)
			}
			return searchQuery(as, after, subs, first)
		}
		data, err := call(q(!st.NoSubs))
		if err != nil && !st.NoSubs && noSubIssues(err) {
			// A forge without sub-issues: say so once, ask without them from now on.
			st.NoSubs = true
			logf("the forge has no sub-issues (%v): issue entries carry no p/sub", err)
			data, err = call(q(false))
		}
		if err != nil && tooHeavy(err) && first/2 >= MinPage {
			first /= 2
			logf("search page too heavy for GitHub: asking %d a page", first)
			continue // the same page again, smaller
		}
		if err != nil {
			return res, fmt.Errorf("search: %w", err)
		}
		if after == nil {
			if baseHeads, err = decodeRefs(data, refs); err != nil {
				logf("base heads: %v", err)
			}
		}
		sp, err := decodeSearch(data)
		if err != nil {
			return res, err
		}
		delete(sp, "bh")
		next := map[string]string{}
		for alias, a := range sp {
			for _, n := range a.Nodes {
				switch {
				case n.Number == 0:
				case strings.HasPrefix(alias, "c"):
					freshClaims[n.Number] = n
				case n.isPR():
					fresh[n.Number] = toPR(n)
				default:
					freshIssues[n.Number] = toIssue(n)
				}
			}
			if a.PageInfo.HasNextPage {
				next[alias] = a.PageInfo.EndCursor
			}
		}
		if len(next) == 0 {
			break
		}
		after = next
	}

	// Relevance: a PR tracked once stays tracked; a new one is tracked on a label or title hit, else when a changed
	// file matches a path glob (decided once per head; a miss is remembered in skip).
	for n, p := range fresh {
		if st.PRs[n] != nil {
			continue
		}
		hit := m.quick(p.Title, p.Labels)
		if !hit && f.HasPaths() && st.Skip[n] != cut(p.Facts.Oid, 12) {
			files, more := p.Files, p.FilesMore
			hit = f.PathHit(files)
			for pg := 0; !hit && more != "" && pg < MaxFilePages; pg++ {
				data, err := call(filesQuery(in.Watch.Repo, n, more))
				if err != nil {
					return res, fmt.Errorf("files of #%d: %w", n, err)
				}
				if files, more, err = decodeFiles(data); err != nil {
					return res, err
				}
				hit = f.PathHit(files)
			}
			if !hit && p.Facts.State == "OPEN" {
				st.Skip[n] = cut(p.Facts.Oid, 12)
			}
		}
		if !hit {
			if p.Facts.State != "OPEN" {
				delete(st.Skip, n) // a closed head never moves again: forget it
			}
			delete(fresh, n)
			continue
		}
		delete(st.Skip, n)
	}

	// 3. band jobs for every tracked open or fresh head.
	heads := map[string]bool{}
	for _, t := range st.PRs {
		if t.State == "OPEN" {
			heads[t.Head] = true
		}
	}
	for _, p := range fresh {
		heads[cut(p.Facts.Oid, 12)] = true
	}
	jobs := map[string][]mergecheck.Job{}
	if hub != nil {
		hj, err := hub.Jobs(ctx, in.Now.Add(-JobsWindow))
		if err != nil {
			logf("band hub: %v (band jobs unknown this pass)", err)
		}
		for _, j := range hj {
			sha := cut(j.param("sha"), 12)
			if !heads[sha] || !strings.HasPrefix(j.Queue, "example.") {
				continue
			}
			if present(j.Result.CancelledBy) || j.State == "cancelled" {
				continue
			}
			// As owner-control graph.py: the hub's verdict, else PASS when ok or passed by a descendant (a
			// check-ni a descendant head passed counts at this head), else FAIL when failed or dead, else none yet.
			mj := mergecheck.Job{ID: j.ID, Queue: j.Queue, Tests: j.param("tests"), State: j.State, Verdict: j.Result.Verdict}
			switch {
			case mj.Verdict != "":
			case j.Result.OK != nil && *j.Result.OK || present(j.Result.PassByDescendant):
				mj.Verdict = "PASS"
			case j.State == "failed" || j.State == "dead":
				mj.Verdict = "FAIL"
			}
			if mj.Verdict == "PASS" {
				_, knownT := st.Tests[j.ID]
				_, knownC := st.Crates[j.ID]
				wantT := contains(mergecheck.TestJobs, j.Queue) && !knownT
				wantC := j.Queue == "work.check-ni" && !knownC
				if wantT || wantC {
					if c, err := hub.Tests(ctx, j.ID); err == nil {
						if c.TestsRun != nil {
							st.Tests[j.ID] = *c.TestsRun
						}
						if c.Crates != nil && j.Queue == "work.check-ni" {
							st.Crates[j.ID] = *c.Crates
						}
					}
				}
				if n, ok := st.Crates[j.ID]; ok {
					mj.Crates = &n
				}
			}
			jobs[sha] = append(jobs[sha], mj)
		}
	}
	marks := boardMarks(in.Board)

	// 2. the re-read: tracked open PRs not in the search whose facts may have moved without an update. A PR re-read
	// only because it was settling waits for its head to move (git ls-refs, no quota) or for SettleEvery.
	var reread, settlingOnly []int
	for n, t := range st.PRs {
		if _, ok := fresh[n]; ok || t.State != "OPEN" && !migrating {
			continue
		}
		switch {
		case migrating || t.Held || t.Inputs != digest([]any{jobsFor(jobs, st.Tests, t.Head), marks.of(n)}):
			reread = append(reread, n)
		case t.Settling:
			settlingOnly = append(settlingOnly, n)
		}
	}
	// The board (pr.<n>, its 5-min snapshot) is the PR state for every PR it carries (Monitor GO 11-17): a settling
	// PR on it is re-read only when its board state moved; any tracked open PR whose settled mergeability the board
	// shows changed is re-read (the read rewrites its entry and pings a turn into conflict). A PR the board lacks,
	// or a stale board, takes the GitHub path.
	bd := boardPRs(in.Board, in.Now)
	queued := map[int]bool{}
	for _, n := range reread {
		queued[n] = true
	}
	var offBoard []int
	boardMoved := 0
	for _, n := range settlingOnly {
		b, ok := bd[n]
		switch {
		case !ok:
			offBoard = append(offBoard, n)
		case b.digest != st.PRs[n].Board:
			reread, queued[n] = append(reread, n), true
			boardMoved++
		}
	}
	for n, t := range st.PRs {
		b, ok := bd[n]
		if _, isFresh := fresh[n]; !ok || isFresh || queued[n] || t.State != "OPEN" {
			continue
		}
		if (b.mergeable == "MERGEABLE" || b.mergeable == "CONFLICTING") && b.mergeable != t.Mergeable {
			reread, queued[n] = append(reread, n), true
			boardMoved++
		}
	}
	if len(bd) > 0 {
		logf("board: %d tracked PR(s) on it, %d re-read on a board change", len(bd), boardMoved)
	}
	reread = append(reread, settleDue(ctx, gh, &st, in, offBoard, logf)...)
	// 2b. the base-head watch: a base that moved re-asks its PRs' mergeability (conflict.go).
	inFull := map[int]bool{}
	for n := range fresh {
		inFull[n] = true
	}
	for _, n := range reread {
		inFull[n] = true
	}
	// The mergeability reads ride the re-read's first call; a PR whose settled mergeability changed is re-read in
	// full by one more.
	mergeAsk := basesToAsk(&st, refs, baseHeads, inFull, logf)
	if len(bd) > 0 { // the board's mergeability stands for the PRs it carries
		kept := mergeAsk[:0]
		for _, n := range mergeAsk {
			if _, ok := bd[n]; !ok {
				kept = append(kept, n)
			}
		}
		mergeAsk = kept
	}
	sort.Ints(reread)
	chunk, light := SearchPage, LightPage
	for i := 0; i < len(reread) || len(mergeAsk) > 0; {
		part := reread[i:min(i+chunk, len(reread))]
		mpart := mergeAsk[:min(light, len(mergeAsk))]
		data, err := call(withMerge(batchQuery(in.Watch.Repo, part, nil, false), mpart))
		if err != nil && tooHeavy(err) {
			if len(part) > 0 && chunk/2 >= MinPage {
				chunk /= 2
				logf("re-read batch too heavy for GitHub: %d PRs a batch", chunk)
				continue
			}
			if len(mpart) > 0 && light/2 >= MinPage {
				light /= 2
				logf("mergeability batch too heavy for GitHub: %d PRs a batch", light)
				continue
			}
		}
		if err != nil && len(part) == 0 {
			logf("base-head watch: mergeability: %v (asked again next pass)", err)
			st.Recheck = append(st.Recheck, mergeAsk...)
			mergeAsk = nil
			continue
		}
		if err != nil {
			return res, fmt.Errorf("re-read: %w", err)
		}
		i += len(part)
		prs, _, err := decodeBatch(data)
		if err != nil {
			return res, err
		}
		for _, p := range prs {
			fresh[p.Number] = p
		}
		if len(mpart) > 0 {
			mergeAsk = mergeAsk[len(mpart):]
			got, err := decodeMerge(data)
			if err != nil {
				return res, err
			}
			for _, n := range mergeChanged(&st, mpart, got) {
				if !inFull[n] {
					inFull[n] = true
					reread = append(reread, n)
				}
			}
		}
	}

	// 2c. the trees of the heads written verdicts name off the PR head (rule.merge_ready: a same-tree head keeps an
	// approval): one query for every PR this pass, each sha asked once (TrackedPR.Trees).
	trees, err := verdictTrees(&st, fresh, in.Watch.Repo, call)
	if err != nil {
		logf("verdict trees: %v (asked again next pass)", err)
	}

	// PR entries.
	sentNow := map[int]bool{}              // ledger records sent this pass: an ack can only be of an older one
	var conflictPings, pings []plugin.Ping // pings: owner notes recorded on the form, not sent (quiet_pings)
	if st.RCSince == "" {                  // the first pass with RC pings: RCs standing before it are old news (Monitor 11-13)
		st.RCSince = start.Format(time.RFC3339)
	}
	for _, n := range sortedKeys(fresh) {
		p := fresh[n]
		t := st.PRs[n]
		if t == nil {
			t = &TrackedPR{}
			st.PRs[n] = t
		}
		if p.Facts.State == "OPEN" && t.State != "" && t.State != "OPEN" {
			t.Done, t.Outbox, t.Record, t.Acked = 0, 0, "", false // reopened: a later close is a new record
		}
		// GitHub recomputing mergeability (UNKNOWN) is no news: the last settled value stands, in the entry and for
		// the conflict step.
		wasMergeable := t.Mergeable == "MERGEABLE"
		switch p.Facts.Mergeable {
		case "MERGEABLE", "CONFLICTING":
			t.Mergeable = p.Facts.Mergeable
		default:
			p.Facts.LastMergeable = t.Mergeable
		}
		head := cut(p.Facts.Oid, 12)
		js := jobsFor(jobs, st.Tests, head)
		mk := marks.of(n)
		t.Trees = treesOf(p, trees)
		p.withTrees(t.Trees)
		e := prEntry(p, js, mk)
		if filesRE != nil && p.Facts.State == "OPEN" && filesRE.MatchString(p.Title) && filesBy(in.Watch, p.Author) {
			e.Files = Grouped(p.Files, MaxFiles)
		}
		t.State, t.Head, t.Links, t.Owner = p.Facts.State, head, p.Links, ownerOf(owners, p.Author, p.Title)
		t.Board = bd[n].digest
		t.Base = p.Base
		if t.Base == "main" {
			t.Base = ""
		}
		// A turn into conflict (settled, from mergeable) pings the PR's owner role at once, as S5 routes.
		if p.Facts.State == "OPEN" && wasMergeable && settledConflict(p.Facts.Mergeable, p.Facts.MergeState) {
			if role := roleOf(owners, p.Author, p.Title); role != "" {
				ping := plugin.Ping{To: role, Text: oneLine(fmt.Sprintf(
					"scout: PR #%d %q is now CONFLICTING with %s (head %s): rebase it", n, clip(p.Title, MaxTitle), baseOf(t), cut(head, 8)))}
				if t.Base == "" {
					conflictPings = append(conflictPings, ping)
				} else {
					pings = append(pings, ping)
				}
			}
			logf("PR #%d turned conflicting", n)
		}
		// A new architect REQUEST_CHANGES that blocks the PR pings its owner role once per RC comment (Monitor 11-13).
		if mergecheck.ArchBlock(&p.Facts, p.Arch) != "" && p.Arch.At != t.RC {
			if role := roleOf(owners, p.Author, p.Title); role != "" && rcAfter(p.Arch.At, st.RCSince) {
				ping := plugin.Ping{To: role, Text: oneLine(fmt.Sprintf(
					"scout: PR #%d %q is BLOCKED: architect REQUEST_CHANGES at %s (%s): fix and push for a fresh pass",
					n, clip(p.Title, MaxTitle), cut(p.Arch.Sha, 8), p.Arch.At))}
				if t.Base == "" {
					conflictPings = append(conflictPings, ping)
				} else {
					pings = append(pings, ping)
				}
			}
			t.RC = p.Arch.At
			logf("PR #%d blocked by architect RC at %s", n, cut(p.Arch.Sha, 8))
		}
		if p.Facts.State != "OPEN" {
			t.Mergeable = "" // only an open PR's mergeability is asked again
		}
		t.Inputs, t.Settling, t.ReadAt = digest([]any{js, mk}), settling(p), in.Now.Unix()
		if d := digest(e); d != t.Entry {
			raw := model.MustJSON(e)
			if t.Entry == "" {
				res.added = append(res.added, PRKey(n))
			}
			res.Set[PRKey(n)] = raw
			t.Entry, t.Size, t.Held = d, entrySize(PRKey(n), raw), false
		}
		if p.Facts.State != "OPEN" {
			done := unix(p.MergedAt)
			if done == 0 {
				done = unix(p.ClosedAt)
			}
			switch {
			case done != 0:
				t.Done = done
			case t.Done == 0:
				t.Done = in.Now.Unix() // no close time from GitHub: retention counts from when it was first seen closed
			}
			rec, h := record(in.Watch.Repo, n, e)
			if migrating && t.Record != "" {
				t.Record = h // the reshape alone is no new record: the one sent stands (and its ack)
			}
			if h != t.Record {
				sentNow[n] = true
				res.Forms = append(res.Forms, outbox(n, rec))
				t.Record, t.Outbox, t.Acked = h, in.Now.Unix(), false
				logf("PR #%d %s: ledger record to the outbox", n, strings.ToLower(p.Facts.State))
			}
		}
	}

	// Issues: tracked once, stays tracked; a new one on a label or title hit, or when a tracked PR links it. A linked
	// issue the search did not return (not updated since the cursor) is read once by number.
	linked := map[int]bool{}
	for _, t := range st.PRs {
		for _, k := range t.Links {
			linked[k] = true
		}
	}
	var tracked, want []int
	for k, t := range st.Issues {
		if _, seen := freshIssues[k]; !seen && (t.Held || migrating) { // held back at the cap, or a reshape: read again
			tracked = append(tracked, k)
		}
	}
	for k := range linked {
		_, isPR := st.PRs[k]
		_, seen := freshIssues[k]
		if isPR || seen || st.Issues[k] != nil || !retry(st.Missing[k], in.Now) {
			continue
		}
		want = append(want, k)
	}
	sort.Ints(tracked)
	sort.Ints(want)
	reshaped := true // every tracked issue read again (when migrating)
	// Tracked issues in their own batches: a bad linked number fails its whole batch, and must not fail theirs.
	for li, list := range [][]int{tracked, want} {
		what := []string{"tracked issues", "linked issues"}[li]
		for i := 0; i < len(list); i += Batch {
			part := list[i:min(i+Batch, len(list))]
			for _, k := range part {
				if st.Issues[k] == nil {
					st.Missing[k] = in.Now.Unix() // cleared below when it reads as an issue
				}
			}
			data, err := call(batchQuery(in.Watch.Repo, nil, part, !st.NoSubs))
			var issues []Issue
			if err == nil {
				_, issues, err = decodeBatch(data)
			}
			if err != nil {
				logf("%s %v: %v (retried later)", what, part, err)
				if li == 0 {
					reshaped = false
				}
				continue
			}
			for _, is := range issues {
				freshIssues[is.Number] = is
			}
		}
	}
	for _, n := range sortedKeys(freshIssues) {
		is := freshIssues[n]
		delete(st.Missing, n)
		t := st.Issues[n]
		if t == nil {
			if !linked[n] && !m.quick(is.Title, is.Labels) {
				continue
			}
			t = &TrackedIssue{}
			st.Issues[n] = t
		}
		d, lastHuman := issueDigests(is)
		e := IssueEntry{Author: is.Author, Title: clip(is.Title, MaxTitle), State: is.State, Labels: is.Labels, Updated: unix(is.Updated),
			Parent: is.Parent, Subs: is.Subs}
		if e.Labels == nil {
			e.Labels = []string{}
		}
		if is.State == "CLOSED" {
			e.Closed = unix(is.ClosedAt)
		}
		if t.Entry != "" { // a baseline is never news
			if what, by := material(t, is, d, lastHuman); len(what) > 0 {
				pings = append(pings, issuePings(st.PRs, owners, is, what, by, logf)...)
			}
		}
		t.D, t.LastHuman = d, unix(lastHuman)
		if is.State == "OPEN" {
			t.Done = 0
		} else if done := unix(is.ClosedAt); done != 0 {
			t.Done = done
		} else if t.Done == 0 {
			t.Done = in.Now.Unix() // no close time: counted from when it was first seen closed
		}
		t.State = is.State
		if d := digest(e); d != t.Entry {
			raw := model.MustJSON(e)
			if t.Entry == "" {
				res.added = append(res.added, IssueKey(n))
			}
			res.Set[IssueKey(n)] = raw
			t.Entry, t.Size, t.Held = d, entrySize(IssueKey(n), raw), false
		}
	}
	for k := range st.Missing {
		if !linked[k] {
			delete(st.Missing, k)
		}
	}

	// Claims: written on change; a claim no longer one (comment and label gone) removed; a merged or closed one kept
	// KeepClaimClosed after it closed.
	for _, num := range sortedKeys(freshClaims) {
		c, ok := toClaim(freshClaims[num], in.Watch.ClaimBy, in.Watch.ClaimPhrase, in.Watch.ClaimLabel)
		t := st.Claims[num]
		if !ok {
			if t != nil {
				res.Unset = append(res.Unset, ClaimKey(num))
				delete(st.Claims, num)
			}
			continue
		}
		if t == nil {
			t = &TrackedClaim{}
			st.Claims[num] = t
		}
		e := ClaimEntry{Issue: num, PR: c.PR, Title: clip(c.Title, MaxTitle), Files: Grouped(c.Files, MaxFiles), At: unix(c.At), Status: c.Status()}
		switch e.Status {
		case "merged", "closed":
			done := unix(c.PRDone)
			if c.PRState != "MERGED" && c.State == "CLOSED" {
				done = unix(c.ClosedAt)
			}
			if done != 0 {
				t.Done = done
			} else if t.Done == 0 {
				t.Done = in.Now.Unix() // no time from GitHub: counted from when it was first seen closed
			}
		default:
			t.Done = 0
		}
		if d := digest(e); d != t.Entry {
			raw := model.MustJSON(e)
			if t.Entry == "" {
				res.added = append(res.added, ClaimKey(num))
			}
			res.Set[ClaimKey(num)] = raw
			t.Entry, t.Size = d, entrySize(ClaimKey(num), raw)
		}
	}
	for _, num := range sortedKeys(st.Claims) {
		if t := st.Claims[num]; t.Done > 0 && in.Now.Unix()-t.Done > int64(KeepClaimClosed/time.Second) {
			res.Unset = append(res.Unset, ClaimKey(num))
			delete(st.Claims, num)
		}
	}

	// Only a PR of ours on main turning CONFLICTING or BLOCKED wakes its owner; every other owner note (issue
	// changes, other bases) is recorded on the form, quiet_pings, for the owner to read when it next looks.
	res.Pings = conflictPings
	if recordQuiet(&st, pings, in.Now) {
		res.Set["quiet_pings"] = model.MustJSON(st.Quiet)
	}

	// S2: the ledger acks. An ack newer than the record's send, for that record, clears its outbox member.
	// The maintainer (board-inputs ledger_committer.py) commits an outbox member as prs/<n>.json and acks it with the
	// sha256 of the committed bytes: the member matches its ack when CommittedHash(member) is the ack's hash. A
	// member we replaced since (a newer record) does not match until the maintainer commits that one.
	acks := ledgerAcks(in.Inputs)
	box := model.ObjectOf(in.Inputs["ledger_outbox"])
	for _, n := range sortedKeys(st.PRs) {
		t := st.PRs[n]
		if t.State == "OPEN" || t.Record == "" || t.Acked {
			continue
		}
		a, ok := acks[n]
		member, inBox := box[strconv.Itoa(n)]
		if !ok || !inBox || sentNow[n] || a.Hash != CommittedHash(member) {
			continue // no ack, nothing of ours in the outbox, a newer record just sent, or an ack of another record
		}
		t.Acked = true
		res.Forms = append(res.Forms, outbox(n, nil))
		logf("PR #%d: ledger record acked (%s), outbox member cleared", n, a.Sha)
	}

	// S2: a merged or closed PR's entry stays until its ledger record is acked, and at least KeepClosed; a closed
	// issue's KeepClosed.
	now := in.Now.Unix()
	for _, n := range sortedKeys(st.PRs) {
		if t := st.PRs[n]; t.State != "OPEN" && t.Acked && now-t.Done > int64(KeepClosed/time.Second) {
			res.Unset = append(res.Unset, PRKey(n))
			delete(st.PRs, n)
		}
	}
	for _, n := range sortedKeys(st.Issues) {
		if t := st.Issues[n]; t.State != "OPEN" && t.Done > 0 && now-t.Done > int64(KeepClosed/time.Second) {
			res.Unset = append(res.Unset, IssueKey(n))
			delete(st.Issues, n)
		}
	}

	// Test counts only for jobs on tracked heads.
	keep := map[int64]bool{}
	for _, js := range jobs {
		for _, j := range js {
			keep[j.ID] = true
		}
	}
	for id := range st.Tests {
		if !keep[id] {
			delete(st.Tests, id)
		}
	}
	for id := range st.Crates {
		if !keep[id] {
			delete(st.Crates, id)
		}
	}
	// Entries on the form the state no longer tracks (left by a lost or older state): removed. Not on a pass that
	// starts from nothing, which has not read everything yet.
	if len(prev.PRs)+len(prev.Issues) > 0 {
		gone := map[string]bool{}
		for _, k := range res.Unset {
			gone[k] = true
		}
		var orphans []string
		for _, k := range in.OwnKeys {
			kind, num, _ := strings.Cut(k, ":")
			n, err := strconv.Atoi(num)
			tracked := err == nil && (kind == "pr" && st.PRs[n] != nil || kind == "issue" && st.Issues[n] != nil ||
				kind == "claim" && st.Claims[n] != nil)
			if !tracked && !gone[k] && res.Set[k] == nil {
				orphans = append(orphans, k)
			}
		}
		if len(orphans) > 0 {
			res.Unset = append(res.Unset, orphans...)
			logf("%d entr(y/ies) no longer tracked removed: %v", len(orphans), orphans)
		}
	}
	// A merged or closed PR keeps only what its retention and ledger need.
	for _, t := range st.PRs {
		if t.State != "OPEN" {
			t.Head, t.Inputs, t.Settling, t.Owner, t.Links, t.Mergeable, t.RC = "", "", false, 0, nil, "", ""
		}
	}
	st.Cursor = start.Add(-CursorSkew).Format(time.RFC3339)
	if reshaped {
		st.Schema = SchemaVersion // else the next pass reshapes again
	}
	budget(&st, &res, in, logf)
	res.State = st
	return res, nil
}

// offHead are the shas the PR's written verdicts (the architect's, the automaton's) name other than its head: the
// ones whose tree decides a same-tree head. None when the head's tree is not known.
func offHead(p PR) []string {
	if p.Facts.State != "OPEN" || p.Facts.Tree == "" {
		return nil
	}
	var out []string
	add := func(sha string) {
		if at, _ := mergecheck.AtHead(&mergecheck.Facts{Oid: p.Facts.Oid}, sha, ""); sha != "" && !at && !contains(out, sha) {
			out = append(out, sha)
		}
	}
	if p.Arch != nil && p.Arch.Verdict != "" {
		add(p.Arch.Sha)
	}
	if p.Automaton != nil {
		add(p.Automaton.Head)
	}
	return out
}

// verdictTrees is the tree of every sha offHead names for the fresh PRs: the tracked one when known, else asked in
// one query. A failed query leaves those trees unknown (a same-tree head reads as another head this pass).
func verdictTrees(st *State, fresh map[int]PR, repo string, call func(string) (json.RawMessage, error)) (map[string]string, error) {
	known, seen := map[string]string{}, map[string]bool{}
	var ask []string
	for _, n := range sortedKeys(fresh) {
		for _, sha := range offHead(fresh[n]) {
			if t := st.PRs[n]; t != nil && t.Trees[sha] != "" {
				known[sha] = t.Trees[sha]
			} else if !seen[sha] {
				seen[sha] = true
				ask = append(ask, sha)
			}
		}
	}
	if len(ask) == 0 {
		return known, nil
	}
	data, err := call(treesQuery(repo, ask))
	if err != nil {
		return known, err
	}
	got, err := decodeTrees(data, ask)
	for sha, t := range got {
		known[sha] = t
	}
	return known, err
}

// treesOf is the PR's own slice of the known trees: the shas offHead names now (an older one is dropped).
func treesOf(p PR, known map[string]string) map[string]string {
	var out map[string]string
	for _, sha := range offHead(p) {
		if t := known[sha]; t != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[sha] = t
		}
	}
	return out
}

// withTrees gives the PR's written verdicts the trees of the heads they name (trees: sha -> tree, "-" none).
func (p *PR) withTrees(trees map[string]string) {
	tree := func(sha string) string {
		if t := trees[sha]; t != "-" {
			return t
		}
		return ""
	}
	if p.Arch != nil {
		a := *p.Arch
		a.Tree = tree(a.Sha)
		p.Arch = &a
	}
	if p.Automaton != nil {
		p.AutoTree = tree(p.Automaton.Head)
	}
}

func prEntry(p PR, js headJobs, mk mergecheck.Marks) PREntry {
	var steps []mergecheck.Row
	if p.Facts.State == "OPEN" {
		c := mergecheck.In{Facts: p.Facts, Jobs: js.jobs, Marks: mk, Arch: p.Arch, Files: p.KindFiles()}
		if v := p.Automaton; v != nil {
			c.Written = []mergecheck.Written{{By: mergecheck.Automaton, Verdict: v.Verdict, Sha: v.Head, Tree: p.AutoTree}}
		}
		steps = mergecheck.Checklist(c)
	}
	head8 := short(p.Facts.Oid)
	at := func(sha string) string { // a verdict at the entry's own head leaves h out
		if s := short(sha); s != head8 {
			return s
		}
		return ""
	}
	e := PREntry{Author: p.Author, Title: clip(p.Title, MaxTitle), State: p.Facts.State, Head8: head8, Base: p.Base,
		Checks: checksOf(p), Threads: p.Facts.Unresolved, Mergeable: p.Facts.Mergeable, MergeState: mergecheck.StateOf(&p.Facts, steps),
		Automaton: p.Automaton, Updated: unix(p.Updated), Merged: unix(p.MergedAt), Created: unix(p.Created), Ready: unix(p.ReadyAt),
		Lines: [2]int{p.Additions, p.Deletions}, FilesKind: mergecheck.KindOf(p.KindFiles()), Band: bandOf(js)}
	if p.Facts.State == "CLOSED" {
		e.Closed = unix(p.ClosedAt)
	}
	if p.Facts.LastMergeable != "" {
		e.Mergeable = p.Facts.LastMergeable // recomputing: the last settled value stands
	}
	if e.Base == "main" {
		e.Base = ""
	}
	// An architect RC at the head overrides the step order (Monitor 11-13); a conflict still comes first.
	if b := mergecheck.ArchBlock(&p.Facts, p.Arch); b != "" && e.MergeState != "waiting: conflict" {
		e.MergeState = b
	}
	if e.Ready == e.Created && !p.Facts.Draft {
		e.Ready = 0 // ready when created
	}
	if p.Facts.Draft {
		e.Draft = 1
	}
	if v := e.Automaton; v != nil {
		e.Automaton = &Verdict{Verdict: v.Verdict, Head: at(v.Head)}
	}
	if a := p.Arch; a != nil {
		v := &Verdict{Verdict: a.Verdict, Head: at(a.Sha), At: unix(a.At)}
		if a.Hold {
			v.Verdict, v.Head, v.At = "hold", at(a.HoldSha), unix(a.HoldAt) // h: the head the hold names
		}
		e.Architect = v
	}
	for _, r := range p.Facts.Reviews {
		if strings.EqualFold(r.Login, mergecheck.UserH2) {
			e.UserH2 = &Verdict{Verdict: r.State, Head: at(r.Oid)}
		}
	}
	return e
}

func checksOf(p PR) Checks {
	c := Checks{Rollup: p.Checks}
	if c.Rollup == "" {
		c.Rollup = "NONE"
	}
	for _, x := range p.Facts.Contexts {
		switch x.State {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
			c.Pass++
		case "PENDING":
			c.Pending++
		default:
			c.Fail++
			if len(c.Failing) < 3 {
				c.Failing = append(c.Failing, checkName(x.Name))
			}
		}
	}
	return c
}

// outbox is one ledger_outbox member: the record, or nil to remove it.
func outbox(n int, rec json.RawMessage) plugin.FormWrite {
	v := rec
	if v == nil {
		v = json.RawMessage("null")
	}
	return plugin.FormWrite{Inputs: true, Set: map[string]json.RawMessage{
		"ledger_outbox": model.MustJSON(map[string]json.RawMessage{strconv.Itoa(n): v})}}
}

// record is the ledger record of a merged or closed PR, its final entry, and
// its hash (sha256 of the record without the hash, hex; the state keeps 16
// hex of it and an ack matches on that prefix).
func record(repo string, n int, e PREntry) (json.RawMessage, string) {
	r := map[string]any{"kind": "pr-final", "repo": repo, "pr": n, "entry": e}
	b := model.MustJSON(r)
	h := sha256.Sum256(b)
	r["hash"] = hex.EncodeToString(h[:])
	return model.MustJSON(r), r["hash"].(string)[:16]
}

type ack struct {
	Sha  string `json:"sha"`
	Path string `json:"path"`
	At   string `json:"at"`
	Hash string `json:"hash"`
}

func ledgerAcks(inputs map[string]json.RawMessage) map[int]ack {
	var raw map[string]ack
	_ = json.Unmarshal(inputs["ledger_ack"], &raw)
	out := map[int]ack{}
	for k, a := range raw {
		if n, err := strconv.Atoi(strings.TrimPrefix(k, "#")); err == nil {
			out[n] = a
		}
	}
	return out
}

// CommittedHash is the sha256 (hex) of a ledger record as the maintainer commits
// it: Python's json.dumps(record, indent=2, sort_keys=True,
// ensure_ascii=False) + "\n". Numbers keep their text, keys sort, HTML
// characters stay as they are.
func CommittedHash(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return ""
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if enc.Encode(v) != nil {
		return ""
	}
	h := sha256.Sum256(b.Bytes())
	return hex.EncodeToString(h[:])
}

func unix(rfc3339 string) int64 {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// retry says whether a number last tried at may be tried again (never tried, or MissingRetry ago).
func retry(at int64, now time.Time) bool {
	return at == 0 || now.Unix()-at >= int64(MissingRetry/time.Second)
}

func cut(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// entrySize is what an entry costs on the form: its key and its value.
func entrySize(key string, raw json.RawMessage) int { return len(key) + len(raw) + 4 }

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func settling(p PR) bool {
	if p.Facts.State != "OPEN" {
		return false
	}
	if p.Facts.Mergeable == "UNKNOWN" || p.Facts.MergeState == "UNKNOWN" || p.Checks == "PENDING" || p.Checks == "EXPECTED" {
		return true
	}
	for _, c := range p.Facts.Contexts {
		if c.State == "PENDING" {
			return true
		}
	}
	return false
}

func short(oid string) string {
	if len(oid) > 8 {
		return oid[:8]
	}
	return oid
}

// headJobs are a head's band jobs, newest first, and their known test counts.
type headJobs struct {
	jobs  []mergecheck.Job
	tests map[int64]int
}

func (h headJobs) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Jobs  []mergecheck.Job `json:"jobs"`
		Tests map[int64]int    `json:"tests"`
	}{h.jobs, h.tests})
}

func jobsFor(jobs map[string][]mergecheck.Job, tests map[int64]int, head string) headJobs {
	js := append([]mergecheck.Job(nil), jobs[head]...)
	sort.SliceStable(js, func(i, j int) bool { return js[i].ID > js[j].ID })
	t := map[int64]int{}
	for _, j := range js {
		if n, ok := tests[j.ID]; ok {
			t[j.ID] = n
		}
	}
	return headJobs{jobs: js, tests: t}
}

// marks are the owner-written marks per PR the checklist reads, from the board
// (read-only): the prs row naming the PR, then the item naming it (as
// owner-control).
type marks struct {
	rows  map[int]map[string]any
	items map[int]map[string]any
}

var prNumRE = regexp.MustCompile(`\d{4,}`)

func boardMarks(board map[string]json.RawMessage) marks {
	m := marks{rows: map[int]map[string]any{}, items: map[int]map[string]any{}}
	var prs, items map[string]map[string]any
	_ = json.Unmarshal(board["prs"], &prs)
	_ = json.Unmarshal(board["items"], &items)
	for _, r := range prs {
		if f, ok := r["pr"].(float64); ok {
			m.rows[int(f)] = r
		}
	}
	for _, it := range items {
		for _, s := range prNumRE.FindAllString(fmt.Sprint(it["pr"]), -1) {
			if n, err := strconv.Atoi(s); err == nil {
				if _, taken := m.items[n]; !taken {
					m.items[n] = it
				}
			}
		}
	}
	return m
}

// markKeys are the only fields the checklist reads from a row or item: the proof a red is main-side.
var markKeys = []string{"red_not_ours", "rust_not_ours"}

func (m marks) of(n int) mergecheck.Marks {
	pick := func(src map[string]any) map[string]any {
		out := map[string]any{}
		for _, k := range markKeys {
			if v, ok := src[k]; ok {
				out[k] = v
			}
		}
		return out
	}
	return mergecheck.Marks{Row: pick(m.rows[n]), Item: pick(m.items[n])}
}

// digest is 8 hex of a value's sha256: enough to tell a change, small on the form.
func digest(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:4])
}

// S5: issue changes to the owners of the PRs linking them.

// owner is a compiled OwnerRule.
type owner struct {
	author string
	title  *regexp.Regexp
	role   string
}

var roleRE = regexp.MustCompile(`^@[0-9a-f]{8,32}$`)

func compileOwners(rules []model.OwnerRule) ([]owner, error) {
	var out []owner
	for i, r := range rules {
		o := owner{author: r.Author, role: r.Role}
		if r.Author == "" || !roleRE.MatchString(r.Role) {
			return nil, fmt.Errorf("owner rule %d: want an author and a role @<hex>, got %q -> %q", i, r.Author, r.Role)
		}
		if r.TitleMatch != "" {
			re, err := regexp.Compile(r.TitleMatch)
			if err != nil {
				return nil, fmt.Errorf("owner rule %d: title_match: %w", i, err)
			}
			o.title = re
		}
		out = append(out, o)
	}
	return out, nil
}

// CheckOwners validates owner rules before they are stored (ebac add-scout).
func CheckOwners(rules []model.OwnerRule) error {
	_, err := compileOwners(rules)
	return err
}

// ownerOf is the owner rule of a PR (1-based): the first matching its author (and title), or 0.
func ownerOf(owners []owner, author, title string) int {
	for i, o := range owners {
		if strings.EqualFold(o.author, author) && (o.title == nil || o.title.MatchString(title)) {
			return i + 1
		}
	}
	return 0
}

// roleOf is the owner role of a PR, or "".
func roleOf(owners []owner, author, title string) string {
	if i := ownerOf(owners, author, title); i > 0 {
		return owners[i-1].role
	}
	return ""
}

var checkRE = regexp.MustCompile(`(?m)^[ \t]*[-*+][ \t]+\[([ xX])\][ \t]*(.*?)[ \t]*$`)

// The plan->issues sync edits as a seat's own login, so its edits are told apart by place, not by author: it
// wraps its part of an issue body between two marker LINES, <!-- plan-sync --> and <!-- /plan-sync --> (the whole
// line, surrounding whitespace trimmed; a marker inside other text is not a marker), and the digests are taken over
// the body with every such block stripped, marker lines included (an unclosed block strips to the end).
const (
	syncOpen  = "<!-- plan-sync -->"
	syncClose = "<!-- /plan-sync -->"
)

// stripSync is the body without its plan-sync blocks.
func stripSync(body string) string {
	var keep []string
	in := false
	for _, line := range strings.Split(body, "\n") {
		switch t := strings.TrimSpace(line); {
		case !in && t == syncOpen:
			in = true
		case in && t == syncClose:
			in = false
		case !in:
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// issueDigests are an issue's digests, and the time of its newest human comment.
func issueDigests(is Issue) (IssueDigests, string) {
	body := stripSync(strings.ReplaceAll(is.Body, "\r\n", "\n"))
	var check []string
	for _, m := range checkRE.FindAllStringSubmatch(body, -1) {
		check = append(check, strings.ToLower(m[1])+"|"+m[2])
	}
	rest := strings.TrimSpace(checkRE.ReplaceAllString(body, ""))
	labels := append([]string(nil), is.Labels...)
	for i := range labels {
		labels[i] = strings.ToLower(labels[i])
	}
	sort.Strings(labels)
	d := IssueDigests{Body: digest(rest), Checklist: digest(check), Labels: digest(labels)}
	last := ""
	for _, c := range is.Comments {
		if human(c.By) {
			d.HumanComments++
			if c.At > last {
				last = c.At
			}
		}
	}
	return d, last
}

// human says whether an actor's change is news: not a bot. An unknown actor (a deleted account, an event beyond
// the timeline read) counts as human: a lost human change is worse than a stray ping.
func human(l *login) bool {
	return l == nil || !l.bot()
}

// material is what changed on a tracked issue since the last pass, by whom, leaving out what a bot did (the sync's
// edits inside its blocks never move the digests).
func material(t *TrackedIssue, is Issue, d IssueDigests, lastHuman string) ([]string, []string) {
	var what, by []string
	add := func(part string, l *login) {
		if !human(l) {
			return
		}
		what = append(what, part)
		who := "?"
		if l != nil {
			who = l.Login
		}
		if !contains(by, who) {
			by = append(by, who)
		}
	}
	if d.Body != t.D.Body {
		add("body", is.BodyBy)
	}
	if d.Checklist != t.D.Checklist {
		add("checklist", is.BodyBy)
	}
	if d.Labels != t.D.Labels {
		add("labels", is.LabelsBy)
	}
	if is.State != t.State {
		add("state "+strings.ToLower(is.State), is.StateBy)
	}
	if unix(lastHuman) > t.LastHuman {
		for i := len(is.Comments) - 1; i >= 0; i-- {
			if c := is.Comments[i]; c.At == lastHuman {
				add("comment", c.By)
				break
			}
		}
	}
	return what, by
}

// issuePings are one line per owner role of the open tracked PRs linking the issue.
func issuePings(prs map[int]*TrackedPR, owners []owner, is Issue, what, by []string, logf func(string, ...any)) []plugin.Ping {
	byRole := map[string][]string{}
	var roles []string
	for _, n := range sortedKeys(prs) {
		t := prs[n]
		if t.State != "OPEN" || !containsInt(t.Links, is.Number) {
			continue
		}
		role := ""
		if t.Owner > 0 && t.Owner <= len(owners) {
			role = owners[t.Owner-1].role
		}
		if role == "" {
			logf("issue #%d changed: PR #%d has no owner rule", is.Number, n)
			continue
		}
		if _, ok := byRole[role]; !ok {
			roles = append(roles, role)
		}
		byRole[role] = append(byRole[role], "#"+strconv.Itoa(n))
	}
	if len(roles) == 0 {
		logf("issue #%d changed (%s by %s): no open tracked PR links it", is.Number, strings.Join(what, ", "), strings.Join(by, ", "))
		return nil
	}
	title := is.Title
	if len(title) > 60 {
		title = title[:59] + "~"
	}
	var out []plugin.Ping
	for _, role := range roles {
		out = append(out, plugin.Ping{To: role, Text: oneLine(fmt.Sprintf("scout: issue #%d %q changed: %s by %s; linked PR %s; %s",
			is.Number, title, strings.Join(what, ", "), strings.Join(by, ", "), strings.Join(byRole[role], " "), is.URL))})
	}
	return out
}

// SettleEvery bounds how long a settling PR whose head has not moved goes without a re-read (checks completing and
// mergeability settling move no ref).
const SettleEvery = 10 * time.Minute

// PullHeader reads PR head shas off the git refs at no GraphQL quota (forge.GH.PullHeads).
type PullHeader interface {
	PullHeads(ctx context.Context, repo string, prs []int) (map[int]string, error)
}

// settleDue is the settling PRs to re-read this pass: those last read SettleEvery ago, and those whose head moved by
// the git refs (one ls-refs request for the rest). Without the refs (no PullHeader, an error) every one is due.
func settleDue(ctx context.Context, gh GitHub, st *State, in Pass, prs []int, logf func(string, ...any)) []int {
	var due, ask []int
	for _, n := range prs {
		if in.Now.Unix()-st.PRs[n].ReadAt >= int64(SettleEvery/time.Second) {
			due = append(due, n)
		} else {
			ask = append(ask, n)
		}
	}
	if len(ask) == 0 {
		return due
	}
	ph, ok := gh.(PullHeader)
	if !ok {
		return append(due, ask...)
	}
	sort.Ints(ask)
	heads, err := ph.PullHeads(ctx, in.Watch.Repo, ask)
	if err != nil {
		logf("pull heads: %v (settling PRs re-read)", err)
		return append(due, ask...)
	}
	quiet := 0
	for _, n := range ask {
		if h, ok := heads[n]; !ok || cut(h, 12) != st.PRs[n].Head {
			due = append(due, n)
		} else {
			quiet++
		}
	}
	if quiet > 0 {
		logf("settling: %d PR(s) not re-read (heads unmoved)", quiet)
	}
	return due
}

// recordQuiet keeps the newest MaxQuiet owner notes, oldest first; true when any were added.
func recordQuiet(st *State, fresh []plugin.Ping, now time.Time) bool {
	if len(fresh) == 0 {
		return false
	}
	at := now.UTC().Format(time.RFC3339)
	for _, p := range fresh {
		st.Quiet = append(st.Quiet, Quiet{At: at, To: p.To, Text: p.Text})
	}
	if over := len(st.Quiet) - MaxQuiet; over > 0 {
		st.Quiet = append([]Quiet(nil), st.Quiet[over:]...)
	}
	return true
}

func containsInt(list []int, k int) bool {
	for _, x := range list {
		if x == k {
			return true
		}
	}
	return false
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 400 {
		s = s[:399] + "~"
	}
	return s
}

// budget keeps the form under its cap (FormCapBytes). Past it, the oldest merged or closed
// entries go first (a PR's only once its ledger record is sent: the record
// outlives the entry); if that is not enough, entries new this pass wait
// (Held, re-read on later passes). The warning key says so while it lasts,
// and the warn role is pinged once when open entries alone pass the cap.
func budget(st *State, res *Result, in Pass, logf func(string, ...any)) {
	limit := in.Cap
	if limit <= 0 {
		limit = FormCapBytes
	}
	// The bookkeeping of a pruning pass (held flags, the warning digest) adds a little to the state: aim that much under.
	size := func() (int, int) { t, o := FormSize(st); return t + budgetSlack, o }
	total, open := size()
	var pruned, held []string
	if total > limit {
		type cand struct {
			key   string
			claim bool // merged or closed claims go first
			done  int64
			drop  func()
		}
		var cs []cand
		for n, t := range st.Claims {
			if t.Done > 0 && t.Size > 0 {
				n := n
				cs = append(cs, cand{ClaimKey(n), true, t.Done, func() { delete(st.Claims, n) }})
			}
		}
		for n, t := range st.PRs {
			if t.State != "OPEN" && t.Record != "" && t.Size > 0 {
				n := n
				cs = append(cs, cand{PRKey(n), false, t.Done, func() { delete(st.PRs, n) }})
			}
		}
		for n, t := range st.Issues {
			if t.State != "OPEN" && t.Size > 0 {
				n := n
				cs = append(cs, cand{IssueKey(n), false, t.Done, func() { delete(st.Issues, n) }})
			}
		}
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].claim != cs[j].claim {
				return cs[i].claim
			}
			if cs[i].done != cs[j].done {
				return cs[i].done < cs[j].done
			}
			return cs[i].key < cs[j].key
		})
		for _, c := range cs {
			if total, _ = size(); total <= limit {
				break
			}
			c.drop()
			delete(res.Set, c.key)
			res.Unset = append(res.Unset, c.key)
			pruned = append(pruned, c.key)
		}
	}
	if total, _ = size(); total > limit {
		for i := len(res.added) - 1; i >= 0 && total > limit; i-- {
			key := res.added[i]
			kind, num, _ := strings.Cut(key, ":")
			n, _ := strconv.Atoi(num)
			switch kind {
			case "pr":
				if t := st.PRs[n]; t != nil {
					t.Entry, t.Size, t.Held = "", 0, true
				}
			case "issue":
				if t := st.Issues[n]; t != nil {
					t.Entry, t.Size, t.Held = "", 0, true
				}
			case "claim": // written when the search next returns it with room on the form
				if t := st.Claims[n]; t != nil {
					t.Entry, t.Size = "", 0
				}
			}
			delete(res.Set, key)
			held = append(held, key)
			total, _ = size()
		}
	}
	total, open = size()
	warning := ""
	if len(pruned) > 0 || len(held) > 0 || total > limit {
		warning = fmt.Sprintf("form ~%d KB, cap %d KB: %d merged/closed entr(y/ies) pruned oldest first, %d new held back this pass",
			total>>10, limit>>10, len(pruned), len(held))
		logf("%s (pruned %v, held %v)", warning, pruned, held)
	}
	if d := digest(warning); d != st.Warning {
		if warning == "" {
			res.Unset = append(res.Unset, "warning")
		} else {
			res.Set["warning"] = model.MustJSON(map[string]string{"at": in.Now.UTC().Format(time.RFC3339), "text": warning})
		}
		st.Warning = d
	}
	switch {
	case open > limit && !st.Warned && in.Watch.WarnTo != "":
		res.Pings = append(res.Pings, plugin.Ping{To: in.Watch.WarnTo, Text: oneLine(fmt.Sprintf(
			"scout: open entries alone are ~%d KB, past the %d KB form cap; new entries are held back (key warning)", open>>10, limit>>10))})
		st.Warned = true
	case open <= limit*9/10:
		st.Warned = false
	}
}

// present says whether a JSON value is there and truthy (not null, false, 0, "" or empty).
func present(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false", "0", `""`, "{}", "[]":
		return false
	}
	return true
}

// FormSize is what the scout puts on its form: every entry, its own state
// and FormOverhead; and the open entries alone.
func FormSize(st *State) (total, open int) {
	for _, t := range st.PRs {
		total += t.Size
		if t.State == "OPEN" {
			open += t.Size
		}
	}
	for _, t := range st.Issues {
		total += t.Size
		if t.State == "OPEN" {
			open += t.Size
		}
	}
	for _, t := range st.Claims {
		total += t.Size
		if t.Done == 0 {
			open += t.Size
		}
	}
	return total + len(model.MustJSON(st)) + FormOverhead, open
}

// rcAfter says whether RFC 3339 time a is after b; an unreadable a is not (no ping on a time it cannot place).
func rcAfter(a, b string) bool {
	ta, err := time.Parse(time.RFC3339, a)
	tb, err2 := time.Parse(time.RFC3339, b)
	return err == nil && err2 == nil && ta.After(tb)
}

// BoardFresh is how old the board's snapshot may be and still stand for PR state.
const BoardFresh = 15 * time.Minute

// boardPR is what the scout takes from the board's pr.<n>: the state it compares against its own last read.
type boardPR struct {
	mergeable string // MERGEABLE, CONFLICTING, UNKNOWN
	digest    string // head, state, mergeable, merge_state and each check's state
}

// boardPRs reads the board's pr map, by PR number; nil when the board has none or its snapshot is older than
// BoardFresh (or undated): then every PR takes the GitHub path.
func boardPRs(board map[string]json.RawMessage, now time.Time) map[int]boardPR {
	var at string
	if json.Unmarshal(board["snapshot_at"], &at) != nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil || now.Sub(t) > BoardFresh {
		return nil
	}
	var prs map[string]*struct {
		Head       string `json:"head"`
		State      string `json:"state"`
		Mergeable  string `json:"mergeable"`
		MergeState string `json:"merge_state"`
		Checks     map[string]struct {
			State string `json:"state"`
		} `json:"checks"`
	}
	if json.Unmarshal(board["pr"], &prs) != nil {
		return nil
	}
	out := map[int]boardPR{}
	for k, p := range prs {
		n, err := strconv.Atoi(k)
		if err != nil || p == nil || p.Head == "" {
			continue
		}
		checks := map[string]string{}
		for name, c := range p.Checks {
			checks[name] = c.State
		}
		out[n] = boardPR{mergeable: p.Mergeable, digest: digest([]any{p.Head, p.State, p.Mergeable, p.MergeState, checks})}
	}
	return out
}
