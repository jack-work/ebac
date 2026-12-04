package ghcache

import (
	"encoding/json"
	"maps"
	"strings"
	"time"
)

// AlarmFutile: a seat-asked deep read changed nothing, and the form asks the
// same again (#162). The redo fires once per ask; the same ask is not read
// deep again (it would cost a deep read a round, or every wake, for ever)
// until the form or the entity changes (a deep read for another reason that
// moves the write state), or the ask is gone. Its field is the reason the
// form gave (pending-write, ...).
const AlarmFutile = "futile-redo"

// futileGated are the seat-asked reasons the bound applies to. An ack is a
// seat's explicit retry, and a praxis edit is judged by its own hash.
var futileGated = map[string]bool{"pending-write": true, "form-edit": true, "unparseable": true}

// formAskHash is the hash of what a form asks of the cache: its write fields as
// the core read them (sync, which carries acks, and the cache are not asks).
func formAskHash(fv *formView) string {
	return hash12(string(mustJSON(map[string]json.RawMessage{"gh": fv.ghRaw, "want": fv.want.raw, "body": fv.bodyRaw,
		"prbody": fv.prbodyRaw, "merge": fv.mergeRaw, "praxis": fv.praxisRaw})))
}

// writeState is the hash of an entity's write-side bookkeeping: what a deep
// read that served an ask would move (a base, an agreement that pushes or
// moves the base, the renderer's state, a comment create, a conflict, a
// retry, an alarm), and the PR's mark (it moved on GitHub). Left out: read
// times, an agreement that only restates the base (every deep read makes
// one), and the form write's digest (it carries the alarms the sync key
// shows, so showing this bound's own alarm would count as a change).
func writeState(e *Entity) string {
	alarms := map[string]string{}
	for key, a := range e.Alarms {
		alarms[key] = a.Detail // not its time: a re-raise of the same alarm is no change
	}
	var moves *Agreed
	if a := e.Pend; a != nil && (a.Pushed != nil || a.RO != e.RO || string(mustJSON(a.landed(e.Base))) != string(mustJSON(e.Base))) {
		moves = a
	}
	return hash12(string(mustJSON(struct {
		Base       *Base
		RO         string
		Pend       *Agreed
		PB         *PBState
		CommentNew map[string]*CommentNew
		Conflicts  map[string]json.RawMessage
		Tries      map[string]int
		Alarms     map[string]string
		Ended      *Base
		Mark       Mark
		MergeIn    string
		PraxisSeen string
		PraxisBody string
		Render     int
		Sent       []string
	}{e.Base, e.RO, moves, e.PB, e.CommentNew, e.Conflicts, e.Tries, alarms, e.Ended, e.Mark, e.MergeIn, e.PraxisSeen, e.PraxisBody,
		e.Render, e.Sent})))
}

// settling: a body edit waits out PBSettle; its timed wake renders it, so a
// deep read meanwhile that changes nothing is the wait, not a futile ask.
func settling(e *Entity) bool { return e.PB != nil && e.PB.Seen != "" }

// futileAsk: the form asks again what its last seat-asked deep read did not
// serve (Entity.Futile).
func futileAsk(e *Entity, fv *formView, reason string) bool {
	return futileGated[reason] && e.Futile != "" && e.Futile == formAskHash(fv) && !settling(e)
}

// clearFutile drops the bound and its alarm: the ask is served or gone.
func clearFutile(e *Entity) {
	e.Futile = ""
	maps.DeleteFunc(e.Alarms, func(key string, _ Alarm) bool {
		return strings.HasPrefix(key, AlarmFutile+".")
	})
}

// futileProbe is one seat-asked deep read's ask and the write state before it.
type futileProbe struct{ ask, before string }

// judgeFutile is the round's end (#162): a seat-asked deep read that moved none
// of the write state records its ask (Entity.Futile), so the same ask is not
// read deep again; one that moved it (or an entity read deep for any reason
// whose write state moved) clears the bound. Not judged: an entity not read
// deep this round, and one whose write waits for the next round by design
// (held: the round's write cap, the node id not read, the in-flight bytes, an
// inconclusive read; review B1). A seat's body write waits only past its
// settle, which settling() exempts; an issue body re-render is a praxis ask,
// never bounded.
func judgeFutile(asked map[string]futileProbe, ents map[string]*Entity, now time.Time, held map[string]bool) {
	for k, a := range asked {
		e := ents[k]
		if e == nil || !e.DeepAt.Equal(now) || held[k] {
			continue
		}
		if writeState(e) == a.before {
			e.Futile = a.ask
		} else {
			clearFutile(e)
		}
	}
}
