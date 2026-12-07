package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// August auto-requeue (#165): an issue created from an ask naming a queue
// (praxis.queue, inherited from its parent by the praxis CLI) gets one work
// entry on that team queue form, posted, so it is claimable with no
// manual post. The core judges and lands the write (the critic's trusted
// queue_write; set-if-absent) and answers next round in QueueResults.

// AlarmQueue is sync.alarm.queue.<praxis id>: the core refused the work
// entry (the detail says why) or could not write it yet. The issue is
// created either way.
const AlarmQueue = "queue"

// QueuePriority is a sync-posted entry's priority: the queue's owner reorders it.
const QueuePriority = 5

// QueueTextMax bounds the entry's title and acceptance (bytes, cut on a rune boundary): the core refuses an entry over
// model.QueueEntryMax bytes.
const QueueTextMax = 200

// QueueBadID is a refusal the sync makes itself: the ask's id is no praxis id (12 hex), so the core could not
// answer it under that id (review r1 W3).
const QueueBadID = "bad-id"

// queueCreated builds cr's work entry the round its issue is created, and
// writes it (no queue named: nothing). Its fields are model.QueueEntryFields,
// the texts cut to QueueTextMax.
func (c *creator) queueCreated(cr *Create, px map[string]any) {
	if cr.Queue == "" {
		return
	}
	if !model.PraxisIDRe.MatchString(cr.ID) {
		cr.QState, cr.QWhy = "refused", QueueBadID
		c.queueStep(cr.ID, cr) // the alarm, this round already
		return
	}
	by, _ := px["by"].(string)
	if by == "" {
		by = c.p.Maintainer
	}
	// #165b: source and requested_by name the cache and its trigger (the praxis create or split that caused it)
	trigger, _ := px["trigger"].(string)
	if trigger != "split" && trigger != "new" {
		trigger = "create"
	}
	src := fmt.Sprintf("%s praxis %s: %s#%d (praxis id %s)", c.p.Critic, trigger, cr.Repo, cr.Issue, cr.ID)
	if p, _ := px["parent"].(float64); p != 0 {
		src = fmt.Sprintf("%s praxis %s of %s#%d: %s#%d (praxis id %s)", c.p.Critic, trigger, cr.Repo, int(p), cr.Repo, cr.Issue, cr.ID)
	}
	e := map[string]any{"kind": "work", "state": "posted", "state_at": cr.At.UTC().Format(time.RFC3339), "title": cut(cr.Title, QueueTextMax),
		"praxis_id": cr.ID, "issue": cr.Issue, "url": cr.URL, "repo": cr.Repo,
		"source": src, "owner": by, "requested_by": fmt.Sprintf("%s for %s (praxis %s)", c.p.Critic, by, trigger),
		"priority": QueuePriority, "by": "sync"}
	if d, _ := px["delivers"].(string); d != "" {
		e["acceptance"] = cut(d, QueueTextMax)
	}
	if p, _ := px["parent"].(float64); p != 0 {
		e["parent"] = fmt.Sprintf("%s#%d", cr.Repo, int(p))
	}
	cr.QEntry = mustJSON(e)
	c.queued = append(c.queued, queueWrite(cr))
}

func queueWrite(cr *Create) plugin.FormWrite {
	return plugin.FormWrite{Queue: cr.Queue, Set: map[string]json.RawMessage{model.QueueEntryKey(cr.ID): cr.QEntry}}
}

// queueStep follows a created issue's work entry: the core's answer to the
// last write ends it (landed or exists: done) or refuses it (an alarm every
// round the record stays); no answer (the write never reached the core, or
// the store failed) writes it again.
func (c *creator) queueStep(id string, cr *Create) {
	if cr.Queue == "" || cr.QState == "done" {
		return
	}
	if cr.QState == "" {
		res := c.p.QueueResults[id]
		switch {
		case res == model.QueueLanded || res == model.QueueExists:
			cr.QState = "done"
			return
		case strings.HasPrefix(res, model.QueueRefused):
			cr.QState, cr.QWhy = "refused", strings.TrimPrefix(res, model.QueueRefused)
			c.s.logf("praxis_new %s: work entry on %s refused: %s", id, cr.Queue, cr.QWhy)
		default:
			if why, failed := strings.CutPrefix(res, model.QueueError); failed {
				c.regAlarm(AlarmQueue, id, map[string]any{"form": cr.Queue, "key": model.QueueEntryKey(cr.ID), "issue": cr.Issue, "error": why,
					"detail": "the work entry could not be written yet (the queue form unreadable?): written again next round"})
			}
			c.queued = append(c.queued, queueWrite(cr))
			return
		}
	}
	c.regAlarm(AlarmQueue, id, map[string]any{"form": cr.Queue, "key": model.QueueEntryKey(cr.ID), "issue": cr.Issue, "why": cr.QWhy,
		"detail": queueDetail(cr.QWhy)})
}

func queueDetail(why string) string {
	switch why {
	case model.QueueOverDay:
		return fmt.Sprintf("over the queue form's cap of %d entries a day (the queue owner's condition): not posted; the grant's alert role gets at most one note a day, which may not name this entry; post it by hand if it is still wanted", model.QueueMaxPerDay)
	case model.QueueNoGrant, model.QueueNotListed:
		return "the cache may not post on this queue form (trusted queue_write): post the entry by hand, or declare the form"
	case model.QueueCollision:
		return "the entry's key holds another entry: post this one by hand under another id"
	case QueueBadID:
		return "the ask's id is not a praxis id (12 hex): post the entry by hand"
	}
	return "the core refused the work entry: post it by hand"
}
