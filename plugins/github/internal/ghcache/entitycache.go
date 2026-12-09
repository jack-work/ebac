package ghcache

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// The shared state is an INDEX (#71gg D1, design item71gg-DESIGN.md D1): per
// entity only what moves without a deep read (its identity, rule and tier,
// when it was found, seen and marked, the write path's pending agreement and
// its create and reply records). Everything else of an entity (its full mark,
// the base the sync agreed, the PR body renderer's state, the long threads'
// ours, its alarms and over-bound episodes, ...) is its form's cache key,
// written in the round it changes and read back the next round from
// Request.Owned. The index holds a hash of what was written, over a canonical
// encoding (the core reads a form back re-encoded: keys sorted): a cache that
// is not that one (a write that did not land, a seat's edit, a form minted
// again) is a loss, never an input: its entity starts over from a deep read,
// with an alarm. The hash is a 48-bit integrity check, not authentication.

// entityIndex is an Entity's line in the shared state: short keys, unix seconds.
type entityIndex struct {
	Kind        string                 `json:"k,omitempty"`
	Repo        string                 `json:"r"`
	N           int                    `json:"n"`
	Rule        int                    `json:"ru,omitempty"`
	Tier        string                 `json:"t,omitempty"`
	Since       int64                  `json:"si,omitempty"`
	Seen        int64                  `json:"se,omitempty"`
	MarkAt      int64                  `json:"ma,omitempty"`
	EndedAt     int64                  `json:"ea,omitempty"`
	ThreadsWait int64                  `json:"tw,omitempty"`
	NotFound    int                    `json:"nf,omitempty"`
	Mine        bool                   `json:"mi,omitempty"`
	Redo        bool                   `json:"rd,omitempty"`
	ChecksMoved bool                   `json:"cm,omitempty"`
	Pend        *Agreed                `json:"pe,omitempty"`
	Sent        []string               `json:"sn,omitempty"`
	CommentNew  map[string]*CommentNew `json:"cn,omitempty"`
	CacheHash   string                 `json:"c,omitempty"`
	PrevHash    string                 `json:"cp,omitempty"`
	PrevBase    *Base                  `json:"xb,omitempty"`
	PrevRO      string                 `json:"xr,omitempty"`
	PrevPB      *PBState               `json:"xp,omitempty"`
}

// entityCache is an entity form's cache key: what moves only with a deep read
// or a write (same keys as the state before #71gg D1).
type entityCache struct {
	State       string                     `json:"state,omitempty"`
	Mark        Mark                       `json:"mark"`
	DeepAt      time.Time                  `json:"deep_at,omitzero"`
	Digest      string                     `json:"digest,omitempty"`
	PraxisBody  string                     `json:"praxis_body,omitempty"`
	PraxisSeen  string                     `json:"praxis_seen,omitempty"`
	PraxisTitle string                     `json:"praxis_title,omitempty"`
	Unsettled   bool                       `json:"unsettled,omitempty"`
	Epoch       int                        `json:"epoch,omitempty"`
	Render      int                        `json:"render,omitempty"`
	Base        *Base                      `json:"base,omitempty"`
	RO          string                     `json:"ro,omitempty"`
	Alarms      map[string]Alarm           `json:"alarms,omitempty"`
	Conflicts   map[string]json.RawMessage `json:"conflicts,omitempty"`
	Tries       map[string]int             `json:"tries,omitempty"`
	OursThreads map[string]OursThread      `json:"ours_threads,omitempty"`
	Ended       *Base                      `json:"ended,omitempty"`
	Over        map[string]*OverEpisode    `json:"over,omitempty"`
	PB          *PBState                   `json:"pb,omitempty"`
	MergeIn     string                     `json:"merge_in,omitempty"`
	Imported    bool                       `json:"imported,omitempty"`
	Futile      string                     `json:"futile,omitempty"`
}

func unixOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func timeOf(s int64) time.Time {
	if s == 0 {
		return time.Time{}
	}
	return time.Unix(s, 0).UTC()
}

// MarshalJSON writes the entity's index line only: its cache goes to its form.
// An entity whose first cache write is not yet read back is written whole, as
// the state held it before #71gg D1 (with the hash): until its form is seen to
// hold its cache, the state keeps it.
func (e Entity) MarshalJSON() ([]byte, error) {
	if e.unconfirmed {
		type whole Entity
		b, err := json.Marshal((*whole)(&e))
		if err != nil {
			return nil, err
		}
		if b, err = escapeKeys(b); err != nil {
			return nil, err
		}
		return markEscaped(b), nil
	}
	return json.Marshal(entityIndex{Kind: e.Kind, Repo: e.Repo, N: e.N, Rule: e.Rule, Tier: e.Tier, Since: unixOf(e.Since),
		Seen: unixOf(e.Seen), MarkAt: unixOf(e.MarkAt), EndedAt: unixOf(e.EndedAt), ThreadsWait: unixOf(e.ThreadsWait),
		NotFound: e.NotFound, Mine: e.Mine, Redo: e.Redo, ChecksMoved: e.ChecksMoved, Pend: e.Pend, Sent: e.Sent,
		CommentNew: e.CommentNew, CacheHash: e.CacheHash, PrevHash: e.PrevCacheHash, PrevBase: e.PrevBase, PrevRO: e.PrevRO, PrevPB: e.PrevPB})
}

// UnmarshalJSON reads an index line, or a whole entity: as the state held it
// before #71gg D1 (the migration round), or one whose first cache write was
// not yet read back.
func (e *Entity) UnmarshalJSON(b []byte) error {
	var probe struct {
		R   *string `json:"r"`
		Esc int     `json:"key_esc"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return err
	}
	if probe.R == nil {
		type whole Entity
		if probe.Esc == keyEscVersion { // a line written before the escape is read as written
			var err error
			if b, err = unescapeKeys(b); err != nil {
				return err
			}
		}
		if err := json.Unmarshal(b, (*whole)(e)); err != nil {
			return err
		}
		e.unconfirmed = e.CacheHash != "" // a first cache write not yet read back
		return nil
	}
	var ix entityIndex
	if err := json.Unmarshal(b, &ix); err != nil {
		return err
	}
	*e = Entity{Kind: ix.Kind, Repo: ix.Repo, N: ix.N, Rule: ix.Rule, Tier: ix.Tier, Since: timeOf(ix.Since), Seen: timeOf(ix.Seen),
		MarkAt: timeOf(ix.MarkAt), EndedAt: timeOf(ix.EndedAt), ThreadsWait: timeOf(ix.ThreadsWait),
		NotFound: ix.NotFound, Mine: ix.Mine, Redo: ix.Redo, ChecksMoved: ix.ChecksMoved, Pend: ix.Pend, Sent: ix.Sent, CommentNew: ix.CommentNew, CacheHash: ix.CacheHash,
		PrevCacheHash: ix.PrevHash, PrevBase: ix.PrevBase, PrevRO: ix.PrevRO, PrevPB: ix.PrevPB}
	return nil
}

func (e *Entity) cache() entityCache {
	return entityCache{State: e.State, Mark: e.Mark, DeepAt: e.DeepAt, Digest: e.Digest, PraxisBody: e.PraxisBody, PraxisSeen: e.PraxisSeen,
		PraxisTitle: e.PraxisTitle, Unsettled: e.Unsettled, Epoch: e.Epoch, Render: e.Render, Base: e.Base, RO: e.RO, Alarms: e.Alarms,
		Conflicts: e.Conflicts, Tries: e.Tries, OursThreads: e.OursThreads, Ended: e.Ended, Over: e.Over, PB: e.PB, MergeIn: e.MergeIn,
		Imported: e.Imported, Futile: e.Futile}
}

func (e *Entity) setCache(c entityCache) {
	e.State, e.Mark, e.DeepAt, e.Digest, e.PraxisBody, e.PraxisSeen = c.State, c.Mark, c.DeepAt, c.Digest, c.PraxisBody, c.PraxisSeen
	e.PraxisTitle, e.Unsettled, e.Epoch, e.Render, e.Base, e.RO, e.Alarms = c.PraxisTitle, c.Unsettled, c.Epoch, c.Render, c.Base, c.RO, c.Alarms
	e.Conflicts, e.Tries, e.OursThreads, e.Ended, e.Over, e.PB, e.MergeIn, e.Imported = c.Conflicts, c.Tries, c.OursThreads, c.Ended, c.Over, c.PB, c.MergeIn, c.Imported
	e.Futile = c.Futile
}

// canonJSON is raw as the core reads a form key back (decoded and encoded
// again: object keys sorted, numbers and strings in Go's encoding): what the
// cache's hash is taken over, on both sides.
func canonJSON(raw []byte) []byte {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	return mustJSONBytes(v)
}

// emptyCache is the cache of an entity that holds nothing yet.
var emptyCache = string(canonJSON(mustJSONBytes(entityCache{})))

// cacheRaw is e's cache as its form's key holds it (canonical), and its hash.
func (e *Entity) cacheRaw() (json.RawMessage, string) {
	raw := canonJSON(mustJSONBytes(e.cache()))
	return raw, hash12(string(raw))
}

// landPend makes the base its landed agreement agreed (the cache holds the
// base before it): the agreement is kept aside, written into the index again
// unless the cache is written with the base it makes (cacheWrites).
func (e *Entity) landPend() {
	b := e.Pend.landed(e.Base)
	e.Base, e.RO = &b, e.Pend.RO
	e.landedPend, e.Pend = e.Pend, nil
}

// hydration is what the round start found of each entity's cache.
type hydration struct {
	lost     map[string]string // key -> why its cache is lost (alarmed once its syncer is up)
	unminted map[string]bool   // its cache went with a write that minted no form
}

// hydrate gives each entity its cache (#71gg D1): from the state itself when
// the state still carries it (the migration round, or a first cache write not
// yet read back: confirmed here once its form holds it), else from its form
// as the core read it, checked against the index's hash. An entity whose form
// the core holds but did not read this round, and whose cache the state does
// not carry, is cold: neither read deep nor written until its form reads again
// (its cache is unknown, never overwritten).
func hydrate(p Pass, ents map[string]*Entity, logf func(string, ...any)) hydration {
	h := hydration{lost: map[string]string{}, unminted: map[string]bool{}}
	for _, k := range slices.Sorted(maps.Keys(ents)) {
		e := ents[k]
		_, held := p.Children[k]
		owned, read := p.Owned[k]
		got := owned[model.GHCacheChildCacheKey]
		gotHash := ""
		if len(got) > 0 {
			gotHash = hash12(string(canonJSON(got)))
		}
		raw, _ := e.cacheRaw()
		if string(raw) != emptyCache || e.CacheHash == "" {
			// Carried by the state (the migration round, or a first write
			// not yet read back), or nothing cached yet: the state's is the
			// cache. Confirmed once its form holds the one written.
			if e.unconfirmed && (!held || !read || gotHash != e.CacheHash) {
				e.CacheHash = "" // not seen on its form: written again
			}
			e.unconfirmed = false
			continue
		}
		switch {
		case !held:
			// The write that carried its cache minted no form (or the form
			// was retired since): nothing to read back.
			h.unminted[k] = true
			e.CacheHash = ""
		case !read:
			e.cold = true
			logf("%s: its form was not read this round: cold (neither read deep nor written)", k)
		default:
			var c entityCache
			prev := false
			if gotHash == e.PrevCacheHash && gotHash != e.CacheHash && gotHash != "" {
				// The last write of it did not land (the write that carried
				// its cache was kept back by a seat's edit): the form holds the
				// cache before it, and the round redoes it.
				e.CacheHash, prev = gotHash, true
			}
			if gotHash != e.CacheHash || json.Unmarshal(got, &c) != nil {
				why := "its form's cache is not the one written (a write that did not land, a form minted again, or an edit)"
				if len(got) == 0 {
					why = "its form has no cache (a write that did not land, or a form minted again)"
				}
				h.lost[k] = why
				e.CacheHash, e.PrevCacheHash, e.PrevBase, e.PrevRO, e.PrevPB = "", "", nil, "", nil
				logf("%s: cache lost: %s: read deep for a new base", k, why)
				continue
			}
			e.setCache(c)
			e.cachedBase, e.cachedRO, e.cachedPB, e.hydrated = e.Base, e.RO, e.PB, true
			if prev {
				// the base agreed, and the body bookkeeping our own body write
				// left, before the write that did not land
				if e.PrevBase != nil {
					e.Base, e.RO = e.PrevBase, e.PrevRO
				}
				if e.PrevPB != nil {
					e.PB = e.PrevPB
				}
			}
			e.PrevCacheHash, e.PrevBase, e.PrevRO, e.PrevPB = "", nil, "", nil
			if e.Pend != nil && e.Pend.Landed {
				e.landPend()
			}
		}
	}
	return h
}

// cacheWrites put the round's cache writes into its reply (#71gg D1): each
// tracked entity whose cache moved, and each issue archived idle this round.
// The cache goes in the entity's own write when it has one (its gh write, its
// archive, the write that mints its form), else, for a form the core holds, in
// a write of its own ahead of every other write of the reply (no Expect:
// nothing keeps it back but a failure of the core). A first cache (the
// migration, a new entity) is kept whole in the state too, until its form is
// seen to hold it: a write that does not land loses none of it. A folded write kept back
// leaves the cache before it: the index keeps the base this round agreed
// before its writes and the body bookkeeping our body write left (PrevBase,
// PrevRO, PrevPB). A cache moved only by an agreement that landed on it is not
// written: the agreement waits in the index (Agreed.Landed) and makes the same
// base next round. A cold entity writes nothing and keeps its index line.
func cacheWrites(p Pass, ents map[string]*Entity, idled map[string]*Entity, forms []plugin.FormWrite, logf func(string, ...any)) (head []plugin.FormWrite, rest []plugin.FormWrite) {
	own := map[string]int{}
	for i, f := range forms {
		if _, seen := own[f.Key]; !seen && !f.Unarchive && (!f.Retire || f.Keep) {
			own[f.Key] = i
		}
	}
	retired := map[string]bool{}
	for _, f := range forms {
		if f.Retire && !f.Keep {
			retired[f.Key] = true
		}
	}
	one := func(k string, e *Entity) {
		if e.cold {
			return // its index line stays as it is: the cache, and what was kept for a write kept back
		}
		defer func() {
			e.hydrated, e.cachedBase, e.cachedRO, e.cachedPB, e.startBase, e.startRO = false, nil, "", nil, nil, ""
		}()
		e.PrevCacheHash, e.PrevBase, e.PrevRO, e.PrevPB = "", nil, "", nil
		raw, h := e.cacheRaw()
		if h == e.CacheHash || (e.CacheHash == "" && string(raw) == emptyCache) {
			return
		}
		if lp := e.landedPend; lp != nil && e.Pend == nil && e.CacheHash != "" {
			// Moved only by the agreement that landed on its cached base?
			was := *e
			was.Base, was.RO = e.cachedBase, e.cachedRO
			_, wh := was.cacheRaw()
			if made := lp.landed(e.cachedBase); wh == e.CacheHash && string(mustJSON(&made)) == string(mustJSON(e.Base)) && e.RO == lp.RO {
				lp.Landed = true
				e.Pend = lp
				e.Base, e.RO = e.cachedBase, e.cachedRO // as stored: the cache's base, the agreement on it
				e.landedPend = nil
				return
			}
		}
		_, held := p.Children[k]
		first := e.CacheHash == ""
		switch i, has := own[k]; {
		case retired[k]:
			return
		case has:
			if forms[i].Set == nil {
				forms[i].Set = map[string]json.RawMessage{}
			}
			forms[i].Set[model.GHCacheChildCacheKey] = raw
			if held {
				// the write may be kept back (its Expect): the cache before it
				// stays, so what this round agreed before it is kept here
				if string(mustJSON(e.startBase)) != string(mustJSON(e.cachedBase)) || e.startRO != e.cachedRO {
					e.PrevBase, e.PrevRO = e.startBase, e.startRO
				}
				if string(mustJSON(e.PB)) != string(mustJSON(e.cachedPB)) {
					e.PrevPB = e.PB
				}
			}
		case held:
			head = append(head, plugin.FormWrite{Key: k, Set: map[string]json.RawMessage{model.GHCacheChildCacheKey: raw}})
		default:
			if e.Base != nil || len(e.Alarms) > 0 || e.PB != nil {
				logf("%s: no form holds its cache this round (%d B, not minted): read deep again when it is", k, len(raw))
			}
			e.CacheHash = ""
			return
		}
		e.PrevCacheHash, e.CacheHash = e.CacheHash, h
		e.unconfirmed = first
		e.landedPend = nil // its base is in the cache now
	}
	for _, k := range slices.Sorted(maps.Keys(ents)) {
		one(k, ents[k])
	}
	for _, k := range slices.Sorted(maps.Keys(idled)) {
		one(k, idled[k])
	}
	return head, forms
}

// stateLine is the round's D5 line: the state against its bound, the forms
// the core holds after this reply lands against its cap.
func stateLine(r *Result, p Pass) string {
	kids := maps.Clone(p.Children)
	if kids == nil {
		kids = map[string]string{}
	}
	for _, f := range r.Forms {
		switch {
		case f.Retire:
			delete(kids, f.Key)
		case f.Unarchive || len(f.Set) > 0:
			kids[f.Key] = "x"
		}
	}
	return fmt.Sprintf("state %d/%d B, children %d/%d", len(mustJSON(r.State))+len(mustJSON(r.Track)), MaxState, len(kids), model.MaxChildren)
}
