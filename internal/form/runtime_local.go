package form

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gluck/ebac/sdk/model"
)

// A scout's runtime state (Runtime.Scout: the cursor, every tracked PR's and
// issue's head and entry digest, ledger outbox marks) is the core's to keep,
// and it is large: ~47 KB on the effort-github form on 2026-11-12, a third of
// the form, read by nobody but the scout itself. It lives on disk beside the
// store, never on the form:
//
//   - ReadForm reads <Root>/runtime/<form>.scout.json into CriticForm.local,
//     and ebac() overlays Runtime.Scout from it. Keys and Snap stay the form's,
//     so Commit still diffs the real form.
//   - Commit strips system.ebac.runtime.scout from every write, whoever builds
//     it, so no path can put the state back on a form.
//   - SaveRound writes the file after its commit lands, and only when the
//     state is non-empty: a critic loaded without its file never wipes it.
//
// An absent file falls back to the form's copy (the one-time migration: the
// first save moves it); an absent or unreadable file with no form copy is an
// empty state, which the scout reads as a from-nothing pass. The file is
// written after the form, so it is never AHEAD of the entries the form holds:
// a crash in between leaves it behind, and a state that is behind only makes
// the scout rewrite an entry it already wrote.

const localDir = "runtime"

// A keel-branches critic's state (Runtime.KeelBranches: every followed
// branch's head, commits, threads, paths and fact digests) is the same kind of
// thing and lives the same way (#150, 2026-12-04: keel-work's was 178 KB of
// a 258 KB form, so its every state write was refused and each round minted
// its children again): <Root>/runtime/<form>.keel_branches.json, read by
// ReadForm, overlaid by ebac(), stripped from every Commit, written by
// SaveRound after its commit lands. An absent file is the form's copy (the
// first save moves it off the form, a write that shrinks the form, which the
// budget always lets through).
const keelLocalSuffix = ".keel_branches.json"

func (s *Store) keelPath(formID string) string {
	return filepath.Join(s.Root, localDir, strings.TrimPrefix(formID, "@")+keelLocalSuffix)
}

// readKeelLocal returns the form's keel-branches state from disk, or nil.
func (s *Store) readKeelLocal(formID string) json.RawMessage {
	return s.readFile(s.keelPath(formID), "keel-branches state", "starting from the form's copy")
}

// writeKeelLocal replaces the form's keel-branches state on disk atomically;
// empty state is never written.
func (s *Store) writeKeelLocal(formID string, raw json.RawMessage) error {
	return writeAtomic(s.keelPath(formID), raw)
}

func (s *Store) localPath(formID string) string {
	return filepath.Join(s.Root, localDir, strings.TrimPrefix(formID, "@")+".scout.json")
}

// readLocal returns the form's scout state from disk, or nil when there is
// none or it is unreadable (said on Warn: the round then starts from the
// form's copy, or from nothing).
func (s *Store) readLocal(formID string) json.RawMessage {
	return s.readFile(s.localPath(formID), "scout state", "starting from the form's copy")
}

// readFile reads one of ebac's on-disk JSON files, or nil when it is absent
// or unreadable (said on Warn, as what and then).
func (s *Store) readFile(path, what, then string) json.RawMessage {
	b, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			s.warnf("ebac: %s %s unreadable, %s: %v\n", what, path, then, err)
		}
		return nil
	}
	if !json.Valid(b) || len(strings.TrimSpace(string(b))) == 0 {
		s.warnf("ebac: %s %s is not JSON, %s\n", what, path, then)
		return nil
	}
	return json.RawMessage(b)
}

// writeLocal replaces the form's scout state on disk atomically, under a
// unique temp name, so two writers never share a temp file. Empty state is
// never written.
func (s *Store) writeLocal(formID string, raw json.RawMessage) error {
	return writeAtomic(s.localPath(formID), raw)
}

// writeAtomic replaces path with raw through a uniquely named temp file and a
// rename. Empty raw writes nothing.
func writeAtomic(path string, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *Store) warnf(format string, a ...any) {
	var w io.Writer = os.Stderr
	if s.Warn != nil {
		w = s.Warn
	}
	fmt.Fprintf(w, format, a...)
}

// stripScout is stripLocal; a test swaps it to write a form as ebac did
// before the state moved to disk.
var stripScout = stripLocal

// A critic whose own state write was refused (over Budget(), or the critic
// guard) lost that round's state, its children map included: a child it
// minted is no longer recorded, so the next round would mint it AGAIN (#150:
// keel-work minted ~9,450 copies in two days). SaveRound leaves
// <Root>/runtime/<form>.state-refused when its commit is refused and removes
// it when one lands; while it is there the poller mints no child for the
// critic (fail closed) and raises the alarm.
const refusedSuffix = ".state-refused"

// RefusedState is the marker's content.
type RefusedState struct {
	At        time.Time `json:"at"`
	Error     string    `json:"error"`
	AlarmedAt time.Time `json:"alarmed_at,omitzero"`
	// Children is the critic's children map as its refused saves held it
	// (every child minted up to the refusal, by key): the next round reuses
	// a recorded id instead of minting it again, and the save that ends the
	// refusal carries them all (#150 r2 B1).
	Children map[string]string `json:"children,omitempty"`
}

// holdsAll says whether the critic holds every recorded child under its id:
// in its children, or archived (adoptRecorded leaves an archived one where it
// is, so demanding it among the children would pin the refusal: r3 N2).
func holdsAll(w *model.Critic, recorded map[string]string) bool {
	for k, id := range recorded {
		if w.Runtime.Children[k] == id {
			continue
		}
		if _, archived := w.Runtime.ArchivedChildren[k]; archived {
			continue
		}
		return false
	}
	return true
}

// adoptRecorded puts every recorded child the critic lost back in its
// children map (an archived one stays archived).
func adoptRecorded(w *model.Critic, recorded map[string]string) {
	for k, id := range recorded {
		if _, archived := w.Runtime.ArchivedChildren[k]; archived {
			continue
		}
		if w.Runtime.Children == nil {
			w.Runtime.Children = map[string]string{}
		}
		if w.Runtime.Children[k] == "" {
			w.Runtime.Children[k] = id
		}
	}
}

// RecordedChild is the id a refused save recorded for key, "" when none.
func (s *Store) RecordedChild(formID, key string) string {
	r, refused := s.StateRefused(formID)
	if !refused {
		return ""
	}
	return r.Children[key]
}

// DropRecordedChild forgets a recorded child the critic has since retired.
func (s *Store) DropRecordedChild(formID, key string) {
	r, refused := s.StateRefused(formID)
	if !refused || r.Children[key] == "" {
		return
	}
	delete(r.Children, key)
	s.hold(formID, r)
	if err := writeAtomic(s.refusedPath(formID), model.MustJSON(r)); err != nil {
		s.warnf("ebac: state-refused marker %s not rewritten: %v\n", s.refusedPath(formID), err)
	}
}

// Refused says whether err is a refused form write (over the budget, the
// critic guard, or a patch shape figaro refuses), as opposed to figaro failing.
func Refused(err error) bool {
	return errors.Is(err, ErrOverBudget) || errors.Is(err, ErrCriticGuard) || PatchShapeRefused(err)
}

// PatchShapeRefused says whether figaro refused the write's patch shape
// (figaro >= 0.103.2: a dotted member under system or runtime, a dotted
// top-level member, ...: "... nest it instead"). Every retry is refused the
// same way, so it is a refusal (the critic turns unhealthy), not an outage.
// figaro answers it with the generic server code (-32000, shared with
// outages), so the text is the anchor: either of two phrases, so one
// rewording does not hide it (TestPatchShapeIsRefused pins v0.103.2's text).
func PatchShapeRefused(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "nest it instead") || strings.Contains(m, "reads as a path")
}

func (s *Store) refusedPath(formID string) string {
	return filepath.Join(s.Root, localDir, strings.TrimPrefix(formID, "@")+refusedSuffix)
}

// StateRefused returns the critic form's refused-state record, ok false when
// its last state write landed (or none was refused). It fails CLOSED: a
// refusal held in this process's memory (its file could not be written), a
// marker that cannot be read, or one whose presence cannot be told (any Stat
// error but "does not exist") all read as refused.
func (s *Store) StateRefused(formID string) (RefusedState, bool) {
	s.mu.Lock()
	mem, inMem := s.refusedMem[formID]
	s.mu.Unlock()
	raw := s.readFile(s.refusedPath(formID), "state-refused marker", "treating it as refused")
	if raw != nil {
		var r RefusedState
		_ = json.Unmarshal(raw, &r)
		if inMem && r.AlarmedAt.Before(mem.AlarmedAt) {
			r.AlarmedAt = mem.AlarmedAt
		}
		return r, true
	}
	if inMem {
		return mem, true
	}
	if _, err := os.Stat(s.refusedPath(formID)); err != nil && errors.Is(err, fs.ErrNotExist) {
		return RefusedState{}, false
	} else if err != nil {
		return RefusedState{Error: "marker state unknown: " + err.Error()}, true
	}
	return RefusedState{Error: "unreadable marker"}, true // present but unreadable: fail closed
}

// NoteAlarmed records when the refusal was last alarmed (the poller wakes at
// most once per AlarmEvery); held in memory too, so an unwritable state
// directory cannot make it wake every round.
func (s *Store) NoteAlarmed(formID string, at time.Time) error {
	r, ok := s.StateRefused(formID)
	if !ok {
		return nil
	}
	r.AlarmedAt = at.UTC()
	s.hold(formID, r)
	return writeAtomic(s.refusedPath(formID), model.MustJSON(r))
}

// MarkStateRefused records that formID's own state write was refused
// (SaveRound calls it). The record is held in memory FIRST, so a marker the
// disk refuses (ENOSPC, read-only) still blocks minting in this process; the
// first refusal's time and the last alarm's survive a re-mark.
func (s *Store) MarkStateRefused(formID string, err error, children map[string]string) error {
	r, _ := s.StateRefused(formID)
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	r.Error = err.Error()
	for k, id := range children {
		if r.Children == nil {
			r.Children = map[string]string{}
		}
		r.Children[k] = id
	}
	s.hold(formID, r)
	return writeAtomic(s.refusedPath(formID), model.MustJSON(r))
}

func (s *Store) hold(formID string, r RefusedState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusedMem == nil {
		s.refusedMem = map[string]RefusedState{}
	}
	s.refusedMem[formID] = r
}

// ClearStateRefused ends a refusal: called only after a state write that
// carries every child minted since the refusal has landed (the poller's
// post-landForms save), never by the round's pre-mint save (#150 review B1).
// A marker that cannot be removed keeps the refusal (fail closed).
func (s *Store) ClearStateRefused(formID string) {
	if err := os.Remove(s.refusedPath(formID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.warnf("ebac: state-refused marker %s not removed (minting stays blocked): %v\n", s.refusedPath(formID), err)
		return
	}
	s.mu.Lock()
	delete(s.refusedMem, formID)
	s.mu.Unlock()
}

// localRuntime are the runtime members kept on disk, never on a form.
var localRuntime = []string{"scout", "keel_branches"}

// stripLocal removes the disk-kept runtime members (system.ebac.runtime.scout
// and .keel_branches) from a write's set. It touches nothing when the set
// carries none of them, and never adds a member.
func stripLocal(set map[string]json.RawMessage) {
	raw, ok := set["system"]
	if !ok {
		return
	}
	system := model.ObjectOf(raw)
	ebacRaw, ok := system["ebac"]
	if !ok {
		return
	}
	e := model.ObjectOf(ebacRaw)
	rtRaw, ok := e["runtime"]
	if !ok {
		return
	}
	rt := model.ObjectOf(rtRaw)
	found := false
	for _, k := range localRuntime {
		if _, ok := rt[k]; ok {
			delete(rt, k)
			found = true
		}
	}
	if !found {
		return
	}
	e["runtime"] = model.MustJSON(rt)
	system["ebac"] = model.MustJSON(e)
	set["system"] = model.MustJSON(system)
}
