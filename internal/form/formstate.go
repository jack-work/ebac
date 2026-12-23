package form

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/sdk/brief"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/trigger"
	"github.com/jack-work/figaro/api/form"
)

// A critic's role form IS its state. Config, runtime, and the observed pull
// requests all live there, and every save is one patch diffed against the
// live form, so the form's history is the audit log of each PR as ebac saw it
// and the seat studying the form reads each round's change as its diff.
//
//	kind, critic                 config (seat-visible)
//	prs.<pr>                     the PR's heads and counts (prs_local.go); the
//	                             digest tree the next round diffs against is on disk
//	harness, harness_protocol_N  the standing protocol
//	post.<id>                    the outbox (outbox.go)
//	system.ebac                  runtime, incl. the outbox watermark (never shown to seats)

const criticKind = "ebac.critic"

type EbacState struct {
	Runtime  model.Runtime `json:"runtime"`
	Round    int           `json:"snapshot_round,omitempty"`
	TakenAt  time.Time     `json:"snapshot_taken_at,omitempty"`
	Complete bool          `json:"snapshot_complete,omitempty"`
	Note     string        `json:"snapshot_note,omitempty"`
}

// The form keeps what the next round compares against, never the text:
// figaro writes a form's whole state at the head of every log segment, so
// state is held under FormStateBudget. Bodies reach the seat through inbox.

// formItem is one comment or review: identity and digest, no body.
type formItem struct {
	By  string `json:"by"`
	D   string `json:"d"`
	I   int    `json:"i,omitempty"`   // position in its thread
	S   string `json:"s,omitempty"`   // review state
	P   bool   `json:"p,omitempty"`   // pending: not published
	Bot bool   `json:"bot,omitempty"` // bot author
	St  bool   `json:"st,omitempty"`  // bot verdict stamped under a person
}

type formThread struct {
	R bool                 `json:"r,omitempty"` // resolved
	O bool                 `json:"o,omitempty"` // outdated
	C map[string]*formItem `json:"c"`
}

// formPR is one PR's detail as stored; FromCache marks one a view built
// from a GitHub-cache entity (the next round diffs it, never re-baselines).
type formPR struct {
	Key            model.PRKey            `json:"key"`
	Owner          string                 `json:"owner"`
	Repo           string                 `json:"repo"`
	Number         int                    `json:"number"`
	URL            string                 `json:"url"`
	Title          string                 `json:"title"`
	Author         string                 `json:"author"`
	State          string                 `json:"state"`
	IsDraft        bool                   `json:"is_draft,omitempty"`
	HeadSHA        string                 `json:"head_sha"`
	ReviewDecision string                 `json:"review_decision,omitempty"`
	UpdatedAt      string                 `json:"updated_at,omitempty"` // #108: pruneClosed ages an ended PR by it
	Complete       bool                   `json:"complete"`
	Pending        []model.PendingReview  `json:"pending_reviews,omitempty"`
	NoDetail       bool                   `json:"no_detail,omitempty"`
	FromCache      bool                   `json:"from_cache,omitempty"`
	ReviewSource   string                 `json:"review_source,omitempty"`
	Threads        map[string]*formThread `json:"threads"`
	Reviews        map[string]*formItem   `json:"reviews"`
	Comments       map[string]*formItem   `json:"comments"`
}

func prsTree(s *model.Snapshot) map[string]*formPR {
	out := map[string]*formPR{}
	if s == nil {
		return out
	}
	for k, p := range s.PRs {
		f := &formPR{Key: p.Key, Owner: p.Owner, Repo: p.Repo, Number: p.Number, URL: p.URL, Title: p.Title,
			Author: p.Author, State: p.State, IsDraft: p.IsDraft, HeadSHA: p.HeadSHA, ReviewDecision: p.ReviewDecision,
			UpdatedAt: p.UpdatedAt, Complete: p.Complete, Pending: p.Pending, NoDetail: p.NoDetail, FromCache: p.FromCache,
			ReviewSource: p.ReviewSource, Threads: map[string]*formThread{}, Reviews: map[string]*formItem{}, Comments: map[string]*formItem{}}
		for id, th := range p.Threads {
			t := &formThread{R: th.IsResolved, O: th.IsOutdated, C: map[string]*formItem{}}
			for i, c := range th.Comments {
				t.C[c.ID] = &formItem{By: c.Author, D: c.Digest, I: i, P: c.State == "PENDING", Bot: c.IsBot}
			}
			f.Threads[id] = t
		}
		for id, r := range p.Reviews {
			f.Reviews[id] = &formItem{By: r.Author, D: r.BodyDigest(), S: r.State, Bot: r.IsBot, St: r.Stamped}
		}
		for id, c := range p.Comments {
			f.Comments[id] = &formItem{By: c.Author, D: c.Digest, Bot: c.IsBot}
		}
		out[model.PrFormKey(k)] = f
	}
	return out
}

// readItem accepts the compact item and the full objects ebac wrote before
// 2026-10-21, so a form is readable either side of its compaction.
type readItem struct {
	By, D, S        string
	I               *int
	P, Bot, St      bool
	Body, CreatedAt string
}

func (r *readItem) UnmarshalJSON(b []byte) error {
	var m struct {
		By      string `json:"by"`
		D       string `json:"d"`
		I       *int   `json:"i"`
		S       string `json:"s"`
		P       bool   `json:"p"`
		Bot     bool   `json:"bot"`
		St      bool   `json:"st"`
		Author  string `json:"author"`
		Digest  string `json:"digest"`
		Body    string `json:"body"`
		State   string `json:"state"`
		IsBot   bool   `json:"is_bot"`
		Stamped bool   `json:"stamped"`
		Created string `json:"created_at"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*r = readItem{By: model.FirstNonEmpty(m.By, m.Author), D: model.FirstNonEmpty(m.D, m.Digest), S: model.FirstNonEmpty(m.S, m.State),
		I: m.I, P: m.P || m.State == "PENDING", Bot: m.Bot || m.IsBot, St: m.St || m.Stamped, Body: m.Body, CreatedAt: m.Created}
	if r.D == "" && m.Body != "" {
		r.D = model.BodyDigest(m.Body)
	}
	return nil
}

type readThread struct {
	R, O       bool
	C          map[string]*readItem
	IsResolved bool                 `json:"is_resolved"`
	IsOutdated bool                 `json:"is_outdated"`
	Comments   map[string]*readItem `json:"comments"`
}

func (t *readThread) UnmarshalJSON(b []byte) error {
	var m struct {
		R          bool                 `json:"r"`
		O          bool                 `json:"o"`
		C          map[string]*readItem `json:"c"`
		IsResolved bool                 `json:"is_resolved"`
		IsOutdated bool                 `json:"is_outdated"`
		Comments   map[string]*readItem `json:"comments"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*t = readThread{R: m.R || m.IsResolved, O: m.O || m.IsOutdated, C: m.C}
	if t.C == nil {
		t.C = m.Comments
	}
	return nil
}

func prsFromTree(raw json.RawMessage) (map[model.PRKey]*model.PRState, error) {
	out := map[model.PRKey]*model.PRState{}
	if len(raw) == 0 || string(raw) == "null" {
		return out, nil
	}
	var tree map[string]*struct {
		formPR
		Threads  map[string]*readThread `json:"threads"`
		Reviews  map[string]*readItem   `json:"reviews"`
		Comments map[string]*readItem   `json:"comments"`
		N        json.RawMessage        `json:"n"` // a head (prHead): no detail
	}
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, fmt.Errorf("prs: %w", err)
	}
	for _, f := range tree {
		// A member removed on the forge can come back as a null leaf rather
		// than an absent key; null means absent, at every level.
		if f == nil || f.Key == "" {
			continue
		}
		p := &model.PRState{Key: f.Key, Owner: f.Owner, Repo: f.Repo, Number: f.Number, URL: f.URL, Title: f.Title,
			Author: f.Author, State: f.State, IsDraft: f.IsDraft, HeadSHA: f.HeadSHA, ReviewDecision: f.ReviewDecision,
			UpdatedAt: f.UpdatedAt, Complete: f.Complete, Pending: f.formPR.Pending, NoDetail: f.formPR.NoDetail || len(f.N) > 0, FromCache: f.formPR.FromCache,
			ReviewSource: f.formPR.ReviewSource, Threads: map[string]*model.Thread{}, Reviews: map[string]*model.Review{}, Comments: map[string]*model.Comment{}}
		for id, t := range f.Threads {
			if t == nil {
				continue
			}
			th := &model.Thread{ID: id, IsResolved: t.R, IsOutdated: t.O}
			type ordered struct {
				c   *model.Comment
				pos int
				at  string
			}
			var cs []ordered
			for cid, it := range t.C {
				if it == nil {
					continue
				}
				c := &model.Comment{ID: cid, Author: it.By, Digest: it.D, IsBot: it.Bot, CreatedAt: it.CreatedAt}
				if it.P {
					c.State = "PENDING"
				}
				pos := -1
				if it.I != nil {
					pos = *it.I
				}
				cs = append(cs, ordered{c, pos, it.CreatedAt})
			}
			sort.Slice(cs, func(i, j int) bool {
				a, b := cs[i], cs[j]
				if a.pos != b.pos {
					return a.pos < b.pos
				}
				if a.at != b.at {
					return a.at < b.at
				}
				return a.c.ID < b.c.ID
			})
			for _, o := range cs {
				th.Comments = append(th.Comments, o.c)
			}
			p.Threads[id] = th
		}
		for id, it := range f.Reviews {
			if it != nil {
				p.Reviews[id] = &model.Review{ID: id, Author: it.By, State: it.S, Digest: it.D, IsBot: it.Bot, Stamped: it.St}
			}
		}
		for id, it := range f.Comments {
			if it != nil {
				p.Comments[id] = &model.Comment{ID: id, Author: it.By, Digest: it.D, IsBot: it.Bot, CreatedAt: it.CreatedAt}
			}
		}
		out[p.Key] = p
	}
	return out, nil
}

type CriticForm struct {
	ID      string
	Version uint64
	Snap    form.Snapshot
	Keys    map[string]json.RawMessage
	// local is the scout state kept on disk (runtime_local.go), overlaid on
	// Runtime.Scout by ebac(); nil when there is none.
	local json.RawMessage
	// keelLocal is the keel-branches state kept on disk (runtime_local.go),
	// overlaid on Runtime.KeelBranches by ebac(); nil when there is none.
	keelLocal json.RawMessage
	// prsLocal is the PR detail kept on disk (prs_local.go); nil when there
	// is none.
	prsLocal *prsFile
}

func (s *Store) ReadForm(ctx context.Context, id string) (*CriticForm, error) {
	c, err := s.Fig.Node(ctx, id)
	if err != nil {
		return nil, err
	}
	resp, err := c.Form(ctx)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", id, figaro.Gone(err))
	}
	b, err := json.Marshal(resp.Snapshot)
	if err != nil {
		return nil, err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return nil, err
	}
	return &CriticForm{ID: id, Version: resp.Version, Snap: resp.Snapshot, Keys: keys, local: s.readLocal(id), keelLocal: s.readKeelLocal(id), prsLocal: s.readPRsLocal(id)}, nil
}

func (f *CriticForm) ebac() EbacState {
	var sys struct {
		Ebac EbacState `json:"ebac"`
	}
	_ = json.Unmarshal(f.Keys["system"], &sys)
	sys.Ebac.Runtime.Scout = f.local
	sys.Ebac.Runtime.KeelBranches = f.keelLocal
	return sys.Ebac
}

func (f *CriticForm) Critic() (*model.Critic, error) {
	raw, ok := f.Keys[model.CriticKey]
	if !ok {
		return nil, fmt.Errorf("form %s has no critic", f.ID)
	}
	c, err := model.CheckCriticKey(raw)
	if err != nil {
		return nil, fmt.Errorf("form %s: %w", f.ID, err)
	}
	w := *c
	w.FormID = f.ID
	w.FormIgnored = TrustedConfig().Apply(&w)
	w.FormIgnored = append(w.FormIgnored, applyAuthority(&w)...)
	w.Undeclared = undeclared(w.Name, w.FormID)
	w.Runtime = f.ebac().Runtime
	applyDeclaredPRs(&w)
	w.Trigger = f.Keys[trigger.FormKey]
	for _, k := range model.SourceReads[w.SourceName()] {
		if v, ok := f.Keys[k]; ok {
			if w.Reads == nil {
				w.Reads = map[string]json.RawMessage{}
			}
			w.Reads[k] = v
		}
	}
	if w.SourceName() == model.SourceGHCache {
		w.FormIgnored = append(w.FormIgnored, ghConfigIgnored(f.Keys[model.GHCacheConfigKey], w.Maintainer)...)
	}
	return &w, nil
}

func (f *CriticForm) Snapshot() (*model.Snapshot, error) {
	e := f.ebac()
	prs, err := prsOf(f.Keys["prs"], f.prsLocal)
	if err != nil {
		return nil, fmt.Errorf("form %s: %w", f.ID, err)
	}
	if e.TakenAt.IsZero() && len(prs) == 0 {
		return nil, nil // never polled
	}
	name := ""
	if w, err := f.Critic(); err == nil {
		name = w.Name
	}
	return &model.Snapshot{Critic: name, Round: e.Round, TakenAt: e.TakenAt, PRs: prs, Complete: e.Complete, Note: e.Note}, nil
}

// criticForms reads every live form declaring kind ebac.critic: one census.
func (s *Store) criticForms(ctx context.Context) ([]*CriticForm, error) {
	c, err := s.Census(ctx)
	if err != nil {
		return nil, err
	}
	return c.Critics(), nil
}

// ReadConcurrency bounds the form reads one listing has in flight (#100).
const ReadConcurrency = 8

// findCritic locates a critic's form by the name its critic key carries.
// ErrNoCritic: no live form carries the critic (its form is gone, or it never was).
var ErrNoCritic = errors.New("no critic")

func (s *Store) FindCritic(ctx context.Context, name string) (*CriticForm, error) {
	if id, ok := s.knownForm(name); ok {
		f, err := s.ReadForm(ctx, id)
		if err == nil {
			if w, err := f.Critic(); err == nil && w.Name == name {
				return f, nil
			}
		} else if !errors.Is(err, figaro.ErrFormGone) {
			return nil, err
		}
		s.setForm(name, "")
	}
	if f, err := s.locate(ctx, name); err != nil || f != nil {
		return f, err
	}
	forms, err := s.criticForms(ctx)
	if err != nil {
		return nil, err
	}
	var hits []*CriticForm
	for _, f := range forms {
		if w, err := f.Critic(); err == nil && w.Name == name {
			hits = append(hits, f)
		}
	}
	switch len(hits) {
	case 0:
		return nil, fmt.Errorf("%w named %q (try: ebac ls)", ErrNoCritic, name)
	case 1:
		s.setForm(name, hits[0].ID)
		return hits[0], nil
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
	}
	return nil, fmt.Errorf("%d forms claim critic %q (%s): remove the stale ones", len(hits), name, strings.Join(ids, ", "))
}

// locate is critic name's form as ebacd's roster names it (#156b): one endpoint
// request and ONE read instead of a census, which reads every ebac form (with
// ~9.6k orphan children, 64 s; 12-04). nil, nil: no locator, the endpoint is
// down, the roster does not hold the name, or the form it names no longer
// carries the critic (or is archived): the caller lists figaro instead.
// ebacd's roster never names a critic two forms claim (#156b review B3), so a
// duplicate falls back to the census, which refuses with both ids.
func (s *Store) locate(ctx context.Context, name string) (*CriticForm, error) {
	if s.Locate == nil {
		return nil, nil
	}
	id, err := s.Locate(ctx, name)
	if err != nil || id == "" {
		return nil, nil
	}
	f, err := s.ReadForm(ctx, id)
	if errors.Is(err, figaro.ErrFormGone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if w, err := f.Critic(); err != nil || w.Name != name || w.Runtime.Archived || strings.HasPrefix(formName(f), model.ArchivedFormPrefix) {
		return nil, nil // another critic, or an archived form a stale roster still names (#156b review B2)
	}
	s.setForm(name, f.ID)
	return f, nil
}

// formName is a form's name key ("" when absent).
func formName(f *CriticForm) string {
	var n string
	_ = json.Unmarshal(f.Keys["name"], &n)
	return n
}

func (s *Store) LoadCritic(ctx context.Context, name string) (*model.Critic, error) {
	f, err := s.FindCritic(ctx, name)
	if err != nil {
		return nil, err
	}
	w, err := f.Critic()
	if err == nil {
		s.remember(f.ID, f.Keys["critic"])
	}
	return w, err
}

func (s *Store) LoadSnapshot(ctx context.Context, name string) (*model.Snapshot, error) {
	f, err := s.FindCritic(ctx, name)
	if err != nil {
		return nil, err
	}
	return f.Snapshot()
}

// Broken is an ebac critic form whose critic key is unusable: it cannot be
// listed or polled by name, so it is reported instead of dropped.
type Broken struct {
	FormID   string `json:"form"`
	FormName string `json:"name"`   // the form's name key, ebac-<critic>
	Holder   string `json:"holder"` // target-aria
	Err      string `json:"error"`
	Noted    string `json:"noted"` // the form's critic_error as it stands
}

// Critic is the critic name the form was minted for (its name key without
// the ebac- prefix), the only name a broken critic still carries.
func (b Broken) Critic() string { return strings.TrimPrefix(b.FormName, "ebac-") }

// BrokenCritics lists the ebac critic forms whose critic key is unusable.
func (s *Store) BrokenCritics(ctx context.Context) ([]Broken, error) {
	c, err := s.Census(ctx)
	if err != nil {
		return nil, err
	}
	return BrokenOf(c), nil
}

func (s *Store) ListCritics(ctx context.Context) ([]*model.Critic, error) {
	c, err := s.Census(ctx)
	if err != nil {
		return nil, err
	}
	return s.CriticsOf(c), nil
}

// SeedTrigger writes the source's default trigger rules onto a new critic's
// role form, so the holder sees, and can edit, the rules in force.
func (s *Store) SeedTrigger(ctx context.Context, w *model.Critic) error {
	raw := trigger.DefaultFor(w.SourceName()).JSON()
	if err := s.Commit(ctx, w.FormID, func(map[string]json.RawMessage, EbacState) (map[string]json.RawMessage, []string) {
		return map[string]json.RawMessage{trigger.FormKey: raw}, nil
	}); err != nil {
		return fmt.Errorf("seed %s rules on %s: %w", trigger.FormKey, w.FormID, err)
	}
	w.Trigger = raw
	return nil
}

// SaveCritic writes config and runtime.
func (s *Store) SaveCritic(ctx context.Context, w *model.Critic) error {
	return s.Save(ctx, w, nil, nil)
}

// Receipts are outbox fields to merge into post.<id>, by post id.
type Receipts map[string]map[string]json.RawMessage

// Save writes the critic, and the snapshot when one is given, as ONE patch,
// with any outbox receipts merged into the posts they answer.
func (s *Store) Save(ctx context.Context, w *model.Critic, snap *model.Snapshot, receipts Receipts) error {
	return s.SaveRound(ctx, w, snap, receipts, nil)
}

// SaveRound is Save plus the round's fresh inbox items (nil leaves the inbox).
// A landed SaveRound ends a refusal (ClearStateRefused): the critic it saves
// carries every child minted so far.
func (s *Store) SaveRound(ctx context.Context, w *model.Critic, snap *model.Snapshot, receipts Receipts, fresh map[string]model.InboxItem) error {
	return s.saveRound(ctx, w, snap, receipts, fresh, true)
}

// SaveRoundBeforeForms is SaveRound for the round's save that lands BEFORE
// its child forms are minted: it never ends a refusal, because the children
// it is about to mint are not in what it saved (#150 review B1: clearing here
// let a refused post-mint save re-mint every round).
func (s *Store) SaveRoundBeforeForms(ctx context.Context, w *model.Critic, snap *model.Snapshot, receipts Receipts, fresh map[string]model.InboxItem) error {
	return s.saveRound(ctx, w, snap, receipts, fresh, false)
}

func (s *Store) saveRound(ctx context.Context, w *model.Critic, snap *model.Snapshot, receipts Receipts, fresh map[string]model.InboxItem, endsRefusal bool) error {
	if w.FormID == "" {
		return fmt.Errorf("critic %s has no form", w.Name)
	}
	cfg := *w
	cfg.Runtime = model.Runtime{}
	cfgRaw, err := json.Marshal(criticConfig(&cfg))
	if err != nil {
		return err
	}
	set := map[string]json.RawMessage{
		"kind":   model.MustJSON(criticKind),
		"critic": cfgRaw,
	}
	harness, err := json.Marshal(brief.NewHarnessContract(w))
	if err != nil {
		return err
	}
	set["harness"] = harness
	s.setForm(w.Name, w.FormID)
	// The critic key is merged, never overwritten: a `figaro set critic.<field>` that landed after this process
	// loaded the critic survives (critic_merge.go).
	base := s.base(w.FormID)
	var written json.RawMessage
	var conflicts []string
	// The detail goes to disk after the form (prs_local.go); a round with no
	// snapshot reads it back for the protocol view.
	var heads json.RawMessage
	var detail, local *prsFile
	if snap != nil {
		heads, detail = roundPRs(snap)
	} else {
		local = s.readPRsLocal(w.FormID)
	}
	if endsRefusal {
		// #150 r2 B1: the children minted in a round whose own save was
		// refused are recorded with the refusal; this save carries them back
		// into the critic, so it holds every child it has, and only then
		// ends the refusal.
		if r, refused := s.StateRefused(w.FormID); refused {
			adoptRecorded(w, r.Children)
		}
	}
	err = s.Commit(ctx, w.FormID, func(cur map[string]json.RawMessage, sys EbacState) (map[string]json.RawMessage, []string) {
		merged, c, merr := mergeCritic(base, cfgRaw, cur["critic"])
		if merr != nil {
			merged, c = cfgRaw, nil // an unreadable form critic: ours is the only sound one
		}
		set["critic"], written, conflicts = merged, merged, c
		sys.Runtime = w.Runtime
		sys.Runtime.LastError = model.ClipError(w.Runtime.LastError)
		view := snap
		if snap != nil {
			set["prs"] = heads
			sys.Round, sys.TakenAt, sys.Complete, sys.Note = snap.Round, snap.TakenAt, snap.Complete, snap.Note
		} else if prs, err := prsOf(cur["prs"], local); err == nil {
			view = &model.Snapshot{PRs: prs}
		}
		for k := range set {
			if strings.HasPrefix(k, brief.ProtocolKeyPrefix) {
				delete(set, k)
			}
		}
		for i, c := range brief.ProtocolChunks(brief.ProtocolText(w, view, s.Me)) {
			set[fmt.Sprintf("%s%d", brief.ProtocolKeyPrefix, i+1)] = model.MustJSON(c)
		}
		system := model.ObjectOf(cur["system"])
		system["ebac"] = model.MustJSON(sys)
		set["system"] = model.MustJSON(system)
		if fresh != nil {
			set["inbox"] = model.MustJSON(mergeInbox(cur["inbox"], fresh))
		}
		posts := model.ObjectOf(cur["post"])
		changed := false
		for id, fields := range receipts {
			if _, ok := posts[id]; !ok {
				continue // removed since it was read
			}
			p := model.ObjectOf(posts[id])
			for k, v := range fields {
				p[k] = v
			}
			posts[id] = model.MustJSON(p)
			changed = true
		}
		if prunePosts(posts, time.Now()) {
			changed = true
		}
		if changed {
			set["post"] = model.MustJSON(posts)
		}
		remove := retireKeys(w, cur, set)
		for k := range cur {
			// succession and succession_state were the deleted supervisor's keys (step 4 M3): retired on every save.
			if retiredKey(w, k) {
				remove = append(remove, k)
			}
			if strings.HasPrefix(k, brief.ProtocolKeyPrefix) {
				if _, keep := set[k]; !keep {
					remove = append(remove, k)
				}
			}
		}
		return set, remove
	})
	if err != nil {
		if Refused(err) {
			// Fail closed (#150): the round's state (its children map too) is
			// lost, so until a state write lands again the poller mints no
			// child for this critic (StateRefused).
			if merr := s.MarkStateRefused(w.FormID, err, w.Runtime.Children); merr != nil {
				s.warnf("ebac: critic %s: state-refused marker not written: %v\n", w.Name, merr)
			}
		}
		return err
	}
	if endsRefusal {
		if r, refused := s.StateRefused(w.FormID); !refused || holdsAll(w, r.Children) {
			s.ClearStateRefused(w.FormID)
		}
	}
	// After the form, never before: the file is never ahead of the entries
	// the form holds. A failed write does not fail the round: the file stays
	// behind (or absent), and the worst case is one full re-read.
	if err := s.writeLocal(w.FormID, w.Runtime.Scout); err != nil {
		s.warnf("ebac: critic %s: scout state not saved (next round re-reads more): %v\n", w.Name, err)
	}
	if err := s.writeKeelLocal(w.FormID, w.Runtime.KeelBranches); err != nil {
		s.warnf("ebac: critic %s: keel-branches state not saved (next round re-reads more): %v\n", w.Name, err)
	}
	if err := s.writePRsLocal(w.FormID, detail); err != nil {
		s.warnf("ebac: critic %s: PR detail not saved (next round diffs against an older one and may repeat events): %v\n", w.Name, err)
	}
	s.remember(w.FormID, written)
	adoptWritten(w, written)
	if len(conflicts) > 0 {
		warn := s.Warn
		if warn == nil {
			warn = os.Stderr
		}
		fmt.Fprintf(warn, "ebac: critic %s: %s changed on the form during the round; kept the form's value (the round recomputes its own next time)\n",
			w.Name, strings.Join(conflicts, ", "))
	}
	return nil
}

// retiredKey: delta, sync, succession and succession_state are keys of deleted features, removed on every save;
// except sync on the GitHub cache's register, where it is the cache's answer key (sync.praxis_new.<id>,
// model.GHCacheSyncKey).
func retiredKey(w *model.Critic, k string) bool {
	switch k {
	case "delta", "succession", "succession_state":
		return true
	case "sync":
		return w.SourceName() != model.SourceGHCache
	}
	return false
}

// retireKeys renames an archived critic's form out of enumeration; kind
// stays, for history. It removes NOTHING: target-aria is protected since
// figaro 0.77 (only the role's owner may write it), so clearing it refused
// the whole archive patch and `ebac rm --purge` failed (11-19); the form's
// end (its broker kill, or its lease) frees the seat instead.
func retireKeys(w *model.Critic, cur, set map[string]json.RawMessage) []string {
	if w.Runtime.Archived {
		set["name"] = model.MustJSON(model.ArchivedFormPrefix + w.Name)
	}
	return nil
}

// criticConfig is a critic without the fields that live elsewhere.
func criticConfig(w *model.Critic) map[string]any {
	c := deepCopyCritic(w)
	model.Strip(c) // the trusted fields never go back onto the seat-readable form
	b, _ := json.Marshal(c)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	delete(m, "runtime")
	delete(m, "form_id")
	return m
}

// nextBoard applies whole top-level values and removals to a board.
func nextBoard(cur form.Snapshot, set map[string]json.RawMessage, remove []string) (form.Snapshot, error) {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range append(keys, remove...) {
		if strings.Contains(k, ".") {
			return cur, fmt.Errorf("%q is not a top-level key", k)
		}
	}
	next := cur
	for _, k := range keys {
		next = next.SetPath(k, set[k])
	}
	for _, k := range remove {
		next = next.DeletePath(k)
	}
	return next, nil
}

// postKeep is how long a finished post stays on the form after its receipt.
const postKeep = 15 * time.Minute

const (
	unsentKeep  = 48 * time.Hour
	heldKeep    = 30 * 24 * time.Hour
	droppedKeep = 30 * 24 * time.Hour
	unsentBytes = 48 * 1024
)

// prunePosts drops finished posts whose receipt is older than postKeep, or
// that finished before receipts carried done_at. A finished post kept for its
// receipt loses its body once it was sent: the forge has it, and a reply burst
// of full bodies filled the form (ledger-front, 81 posts, 53 KB, 2026-11-17).
// A post that ended unsent (refused, or given up) is the only copy of its text:
// it stays whole for unsentKeep. A form keeps unsentBytes of such texts, the
// newest first; one that does not fit is dropped (dropText), and its receipt
// says so for droppedKeep. A held post
// (Post.Held) stays for heldKeep, under the same limit. Any other unfinished
// post stays whole.
func prunePosts(posts map[string]json.RawMessage, now time.Time) bool {
	var unsent []unsentText
	pruned := false
	strip := func(id string) {
		obj := model.ObjectOf(posts[id])
		if _, has := obj["body"]; has {
			delete(obj, "body")
			posts[id] = model.MustJSON(obj)
			pruned = true
		}
	}
	for id, raw := range posts {
		var p struct {
			model.Post
			DoneAt      string `json:"done_at"`
			TextDropped bool   `json:"text_dropped"`
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		if since, err := time.Parse(time.RFC3339, p.HeldAt); err == nil && !p.Post.Terminal() {
			if now.Sub(since) >= heldKeep {
				delete(posts, id)
				pruned = true
			} else if p.Sent != nil {
				strip(id)
			} else if p.HasBody() {
				unsent = append(unsent, unsentText{id, since})
			}
			continue
		}
		if !p.Post.Terminal() {
			continue
		}
		lost, keep := p.HasBody() && p.Sent == nil, postKeep
		switch {
		case p.TextDropped:
			keep = droppedKeep
		case lost:
			keep = unsentKeep
		}
		t, err := time.Parse(time.RFC3339, p.DoneAt)
		if err != nil || now.Sub(t) >= keep {
			delete(posts, id)
			pruned = true
			continue
		}
		if lost {
			unsent = append(unsent, unsentText{id, t})
			continue
		}
		strip(id)
	}
	return capUnsent(posts, unsent, now) || pruned
}

type unsentText struct {
	id    string
	since time.Time
}

func capUnsent(posts map[string]json.RawMessage, unsent []unsentText, now time.Time) (dropped bool) {
	sort.Slice(unsent, func(i, j int) bool {
		if !unsent[i].since.Equal(unsent[j].since) {
			return unsent[i].since.After(unsent[j].since)
		}
		return unsent[i].id > unsent[j].id
	})
	total := 0
	for _, u := range unsent {
		if n := len(posts[u.id]); total+n <= unsentBytes {
			total += n
			continue
		}
		posts[u.id] = dropText(posts[u.id], now)
		dropped = true
	}
	return dropped
}

func dropText(raw json.RawMessage, now time.Time) json.RawMessage {
	obj := model.ObjectOf(raw)
	var refused string
	_ = json.Unmarshal(obj["refused"], &refused)
	why := fmt.Sprintf("its text was dropped at %s: this form keeps at most %d KiB of unsent texts, the newest first, and this one did not fit", now.UTC().Format(time.RFC3339), unsentBytes/1024)
	if refused != "" {
		why = refused + "; " + why
	}
	delete(obj, "body")
	delete(obj, "held")
	delete(obj, "held_at")
	obj["refused"], obj["text_dropped"], obj["done_at"] = model.MustJSON(why), json.RawMessage("true"), model.MustJSON(now.UTC().Format(time.RFC3339))
	return model.MustJSON(obj)
}

// FormStateBudget caps a form's whole state under figaro's default segment
// (2 MiB): figaro writes the entire state at the head of every log segment,
// so a form near the segment size blocks every write on the box
// (jack-work/figaro#44, 2026-10-21). The budget in force is Budget(): derived
// from the trusted figaro_segment_size (model.FormStateBudget).
const FormStateBudget = 192 * 1024

// Budget is the form state budget in force: model.FormStateBudget of the
// trusted figaro_segment_size (#150).
func Budget() int {
	return model.FormStateBudget(TrustedConfig().FigaroSegmentSize)
}

// ErrOverBudget marks a write refused because it would grow a form's state
// past Budget(). A critic whose own state write is refused loses that
// round's state (its children map included): the poller fails closed on it.
var ErrOverBudget = errors.New("form state over budget")

// checkBudget refuses a write that grows the state past the budget. A write
// that shrinks it always passes, so an oversized form can still be compacted.
func checkBudget(id string, curBytes, nextBytes, budget int) error {
	if nextBytes > budget && nextBytes > curBytes {
		return fmt.Errorf("write %s refused: %w: form state would be %d B, over the %d B budget "+
			"(figaro writes the whole state at every log segment head; jack-work/figaro#44)", id, ErrOverBudget, nextBytes, budget)
	}
	return nil
}

// ErrCriticGuard marks a write refused because it would leave a usable critic
// key unusable (empty, unreadable, nameless, absent, or another critic's).
var ErrCriticGuard = errors.New("critic key guard")

// guardCritic is the last check before any ebac write lands: when the form
// holds a usable critic key, the board after the write must hold one naming
// the same critic. It looks at the board the write would PRODUCE, not at what
// the caller meant to set, so a corruption below the caller (figaro's form
// library before v0.51.8 nulled a deleted key's in-order successor: removing
// blind nulled critic, 2026-11-10) is refused too.
func guardCritic(cur json.RawMessage, nextBoard []byte) error {
	was, err := model.CheckCriticKey(cur)
	if err != nil {
		return nil // nothing usable to protect (a new form, or one already broken: a repair may land)
	}
	var next map[string]json.RawMessage
	if err := json.Unmarshal(nextBoard, &next); err != nil {
		return fmt.Errorf("%w: the next board is unreadable: %v", ErrCriticGuard, err)
	}
	now, err := model.CheckCriticKey(next[model.CriticKey])
	if err != nil {
		return fmt.Errorf("%w: it would leave %s's %v", ErrCriticGuard, was.Name, err)
	}
	if now.Name != was.Name {
		return fmt.Errorf("%w: it would rename critic %s to %q", ErrCriticGuard, was.Name, now.Name)
	}
	return nil
}

func (s *Store) Commit(ctx context.Context, id string, build func(cur map[string]json.RawMessage, sys EbacState) (map[string]json.RawMessage, []string)) error {
	if s.CommitFn != nil {
		return s.CommitFn(ctx, id, build)
	}
	c, err := s.Fig.Node(ctx, id)
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt < 12; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(rand.Intn(attempt*2+1)) * time.Millisecond)
		}
		f, err := s.ReadForm(ctx, id)
		if err != nil {
			return err
		}
		set, remove := build(f.Keys, f.ebac())
		stripScout(set) // the scout state lives on disk, never on a form
		if n, paths := guardItems(f.Keys, set); n > 0 {
			s.warnf("write %s: item guard kept %d field(s) of existing items as they were: %v (total %d)\n",
				id, n, paths, GuardRefused.Load())
		}
		next, err := nextBoard(f.Snap, set, remove)
		if err != nil {
			return fmt.Errorf("write %s: %w", id, err)
		}
		curRaw, _ := json.Marshal(f.Snap)
		nextRaw, err := json.Marshal(next)
		if err != nil {
			return fmt.Errorf("write %s: %w", id, err)
		}
		if err := checkBudget(id, len(curRaw), len(nextRaw), Budget()); err != nil {
			return err
		}
		if err := guardCritic(f.Keys[model.CriticKey], nextRaw); err != nil {
			return fmt.Errorf("write %s refused: %w", id, err)
		}
		patch := next.Diff(f.Snap)
		if patch.IsIdentity() {
			return nil
		}
		if _, lastErr = c.Set(ctx, patch, f.Version); lastErr == nil {
			return nil
		}
		if !figaro.IsVersionConflict(lastErr) {
			return fmt.Errorf("write %s: %w", id, lastErr)
		}
	}
	return fmt.Errorf("write %s: %w", id, lastErr)
}

// Archive exports the critic and its PR state to disk, so the audit survives
// the form's lease, and marks it archived.
func (s *Store) Archive(ctx context.Context, w *model.Critic, snap *model.Snapshot) (string, error) {
	stamp := time.Now().UTC().Format("20060102T150405Z")
	dir := filepath.Join(s.Root, "archive", w.Name+"-"+stamp)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := writeJSONAtomic(filepath.Join(dir, "critic.json"), w); err != nil {
		return "", err
	}
	if snap != nil {
		if err := writeJSONAtomic(filepath.Join(dir, "snapshot.json"), snap); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// adoptWritten brings w's config in line with the critic just written, so a
// value the merge took from the form is not mistaken for a round change by
// the next save of the same w (base would equal the form, mine the stale
// value). A fresh decode, so a field the merge dropped is really gone; what
// the critic key does not carry (form id, runtime, trigger, reads)
// stays w's.
func adoptWritten(w *model.Critic, written json.RawMessage) {
	var fresh model.Critic
	if len(written) == 0 || json.Unmarshal(written, &fresh) != nil {
		return
	}
	fresh.FormID, fresh.Runtime, fresh.Trigger, fresh.Reads = w.FormID, w.Runtime, w.Trigger, w.Reads
	// The written key carries whatever a seat merged in mid-round: the
	// trusted fields are applied again (review e025e175 M2).
	fresh.FormIgnored = TrustedConfig().Apply(&fresh)
	fresh.FormIgnored = append(fresh.FormIgnored, applyAuthority(&fresh)...)
	*w = fresh
}

var (
	trustedOnce sync.Once
	trusted     model.Trusted
	// TrustedPath is the file TrustedConfig reads (tests point it elsewhere).
	TrustedPath = model.TrustedConfigPath
)

// ResetTrusted makes the next TrustedConfig read path (tests).
func ResetTrusted(path string) {
	TrustedPath, trustedOnce, regsOnce = path, sync.Once{}, sync.Once{}
}

// TrustedConfig is ebac's trusted configuration, read once per process. An
// unreadable file fails CLOSED: the default host only and no per-critic
// values, so no form value and no half-read config chooses a command or path.
func TrustedConfig() model.Trusted {
	trustedOnce.Do(func() {
		err := trustedFileGuarded(TrustedPath)
		t := model.DefaultTrusted()
		if err == nil {
			t, err = model.LoadTrusted(TrustedPath)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "ebac: %v: using the defaults (no per-critic keel URL, token command, clone or notes)\n", err)
			t = model.DefaultTrusted()
		}
		trusted = t
	})
	return trusted
}

// deepCopyCritic copies a critic through JSON (Strip must not touch the caller's).
func deepCopyCritic(w *model.Critic) *model.Critic {
	b, _ := json.Marshal(w)
	var c model.Critic
	_ = json.Unmarshal(b, &c)
	return &c
}

// authorityDir holds ebac's own creation records of critics' authority
// (<state>/authority/<form id>.json, written only by `ebac add-*` through
// RegisterAuthority); NewStore sets it. "" = none (tests).
var authorityDir string

// ghConfigIgnored names the write-authority keys a github-cache register's
// seat-writable config key sets that the trusted config does not give it
// config.maintainer differing from the trusted maintainer, and any
// scope, write_fields or approve_prs. Neither ever widens what the cache
// writes or whom it wakes; ebac ls flags them like any ignored form value.
func ghConfigIgnored(raw json.RawMessage, trusted string) []string {
	var c map[string]json.RawMessage
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	var out []string
	if m, ok := c["maintainer"]; ok {
		var s string
		if json.Unmarshal(m, &s) != nil || s != trusted {
			out = append(out, "config.maintainer")
		}
	}
	for _, k := range []string{"scope", "write_fields", "approve_prs"} {
		if _, ok := c[k]; ok {
			out = append(out, "config."+k)
		}
	}
	return out
}

// applyAuthority overlays w's authority from the trusted config, else from
// ebac's creation record; with neither, w is marked NoAuthority (not run)
// and its write/approve and approval settings are cleared (fail closed).
func applyAuthority(w *model.Critic) []string {
	if a := TrustedConfig().Critics[w.FormID].Authority; a != nil {
		return a.Apply(w)
	}
	if a, ok := readAuthority(w.FormID); ok {
		return a.Apply(w)
	}
	w.NoAuthority = true
	least := model.AuthorityOf(w)
	least.Write, least.Approve = false, false
	least.Grant, least.Principal, least.Approver, least.AskFrom, least.Chat, least.ChatAlias = "", "", "", "", "", ""
	least.InputsForm, least.BoardForm = "", ""
	least.Source, least.Mode = "", "" // a critic with no authority runs nothing (review f0f3a1d9 B2)
	least.TeamsChat, least.Logins, least.KnownBreaks = "", nil, nil
	least.Scope, least.WriteFields, least.Maintainer, least.ApprovePRs, least.AutomatedMarkers = nil, nil, "", nil, nil
	least.QueueWrite = nil // no queue form either (#165 r1 W2)
	// No keel writer from a form either.
	least.KeelRepo, least.KeelPaths, least.KeelWriters = "", nil, nil
	_ = least.Apply(w)
	return nil
}

func authorityPath(formID string) (string, bool) {
	id, err := fileID(formID)
	if authorityDir == "" || err != nil {
		return "", false
	}
	return filepath.Join(authorityDir, id+".json"), true
}

func readAuthority(formID string) (model.Authority, bool) {
	p, ok := authorityPath(formID)
	if !ok {
		return model.Authority{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return model.Authority{}, false
	}
	var a model.Authority
	if json.Unmarshal(raw, &a) != nil {
		return model.Authority{}, false
	}
	return a, true
}

// RegisterAuthority records a NEW critic's authority, only from the explicit
// creation paths (ebac add-*, queue promote: CreateCritic), never inferred
// from a form. It records the LEAST authority (model.CreationAuthority: no
// write, no approve, no approval settings, never reviewer mode): every seat
// can run ebac add through the sudo endpoint (review f0f3a1d9 B1), so anything
// more comes only from the trusted config. It never overwrites a record.
func (s *Store) RegisterAuthority(w *model.Critic) error {
	p, ok := authorityPath(w.FormID)
	if !ok {
		return fmt.Errorf("authority record for %q: no state dir or bad form id", w.FormID)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(model.CreationAuthority(w))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("authority record for %s: %w", w.FormID, err)
	}
	defer f.Close()
	_, err = f.Write(b)
	return err
}

// CreateCritic is the one creation path: it records the new critic's least
// authority, then saves it.
func (s *Store) CreateCritic(ctx context.Context, w *model.Critic) error {
	if err := s.RegisterAuthority(w); err != nil {
		return err
	}
	return s.SaveCritic(ctx, w)
}

// SaveCriticRecordingForTest records w's authority AS GIVEN (not the least
// authority CreateCritic records; overwriting, so a test may change it),
// then saves it.
// Live tests only: they make critics whose write/approve the test needs;
// production creates critics only through CreateCritic.
func (s *Store) SaveCriticRecordingForTest(ctx context.Context, w *model.Critic) error {
	return s.SaveRecordingForTest(ctx, w, nil, nil)
}

// SaveRecordingForTest is Save with SaveCriticRecordingForTest's record.
func (s *Store) SaveRecordingForTest(ctx context.Context, w *model.Critic, snap *model.Snapshot, receipts Receipts) error {
	if p, ok := authorityPath(w.FormID); ok {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		b, _ := json.Marshal(model.AuthorityOf(w))
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	return s.Save(ctx, w, snap, receipts)
}

var (
	regsOnce     sync.Once
	regs         map[string]model.Registration
	regsDeclared bool
)

// Registrations are the critics ebac's configuration declares (read once per
// process from TrustedPath); declared is false when it declares none yet.
func Registrations() (map[string]model.Registration, bool) {
	regsOnce.Do(func() {
		var r map[string]model.Registration
		var d bool
		err := trustedFileGuarded(TrustedPath)
		if err == nil {
			r, d, err = model.LoadRegistrations(TrustedPath)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "ebac: %v: no registrations read\n", err)
		}
		regs, regsDeclared = r, d
	})
	return regs, regsDeclared
}

// undeclared says whether a configuration that declares critics leaves this
// one out (by name, at this role form).
func undeclared(name, formID string) bool {
	r, declared := Registrations()
	if !declared {
		return false
	}
	d, ok := r[name]
	return !ok || d.Form != formID
}

// applyDeclaredPRs makes a declared critic's PRs follow its registration
// (critic.prs in ebac's configuration), the one source of truth for declared
// PRs (#88), decided from the form as read (#85b): every PR on the form gets
// an origin (declared if the configuration names it, else seat); a
// declared-origin PR the configuration no longer names leaves; a declared PR
// missing from the form is added (again, if an earlier add was lost) unless a
// round recorded it closed (Runtime.DeclaredClosed); a seat's PRs stay. The
// round's save writes the critic and the record together.
func applyDeclaredPRs(w *model.Critic) {
	r, declared := Registrations()
	if !declared {
		return
	}
	d, ok := r[w.Name]
	if !ok || d.Form != w.FormID {
		return
	}
	var dc struct {
		PRs []model.PRRef `json:"prs"`
	}
	if err := json.Unmarshal(d.Critic, &dc); err != nil {
		return // an unreadable declaration leaves the critic and its record as they are
	}
	want := map[string]bool{}
	for _, p := range dc.PRs {
		want[string(p.Key())] = true
	}
	closed := map[string]bool{}
	for _, k := range w.Runtime.DeclaredClosed {
		closed[k] = true
	}
	was := w.Runtime.PROrigin
	origin := map[string]string{}
	kept := w.PRs[:0]
	for _, p := range w.PRs {
		k := string(p.Key())
		switch {
		case want[k]:
			origin[k] = model.OriginDeclared
		case was[k] == model.OriginDeclared:
			continue // declared once, no longer: leaves the critic
		default:
			origin[k] = model.OriginSeat
		}
		kept = append(kept, p)
	}
	w.PRs = kept
	for _, p := range dc.PRs {
		k := string(p.Key())
		if origin[k] == "" && !closed[k] {
			w.AddPR(p)
			origin[k] = model.OriginDeclared
		}
	}
	// A closed key the configuration no longer names is forgotten: declared
	// again later, it is a new PR to watch.
	var still []string
	for _, k := range w.Runtime.DeclaredClosed {
		if want[k] {
			still = append(still, k)
		}
	}
	w.Runtime.PROrigin, w.Runtime.DeclaredClosed = origin, still
}
