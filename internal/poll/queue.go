package poll

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gluck/ebac/internal/form"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// August auto-requeue (#165): the GitHub cache posts one work entry on a
// regiment queue form for each issue it creates under a parent that names
// the queue. The plugin cannot dial figaro; the core judges each queue
// write against the critic's trusted queue_write and lands it through
// form.Commit, set-if-absent. A refusal or a store failure never fails the
// round: the result is recorded by praxis id in runtime.queue_results and
// the plugin acts on it next round (an alarm, or the write again).

// writeQueue lands one queue write and records its result.
func (p *Poller) writeQueue(ctx context.Context, w *model.Critic, fw plugin.FormWrite) {
	key, entry := queueEntry(fw)
	id := model.QueueEntryPraxisID(entry)
	if !model.PraxisIDRe.MatchString(id) {
		id = key
	}
	record := func(res string) {
		if w.Runtime.QueueResults == nil {
			w.Runtime.QueueResults = map[string]string{}
		}
		w.Runtime.QueueResults[id] = res
		if res != model.QueueLanded && res != model.QueueExists {
			fmt.Fprintf(p.Out, "%s: queue write %s on %s: %s\n", w.Name, key, fw.Queue, res)
		}
	}
	if why := queueRefusal(w, fw); why != "" {
		record(model.QueueRefused + why)
		return
	}
	res := ""
	err := p.Store.Commit(ctx, fw.Queue, func(cur map[string]json.RawMessage, _ form.EbacState) (map[string]json.RawMessage, []string) {
		var out map[string]json.RawMessage
		out, res = queuePatch(cur, key, entry)
		return out, nil
	})
	if err != nil {
		record(model.QueueError + err.Error())
		return
	}
	if res == model.QueueLanded {
		p.countWrite()
	}
	record(res)
}

// queueEntry is a queue write's one entry key and value ("" when it has not exactly one).
func queueEntry(fw plugin.FormWrite) (string, json.RawMessage) {
	if len(fw.Set) != 1 {
		return "", nil
	}
	for k, v := range fw.Set {
		return k, v
	}
	return "", nil
}

// queueRefusal is why a queue write may not land ("" if it may): the trusted
// grant lists its form, it targets nothing else, and its one entry is a
// posted work entry under the key its praxis id derives.
func queueRefusal(w *model.Critic, fw plugin.FormWrite) string {
	switch {
	case w.QueueWrite == nil || len(w.QueueWrite.Forms) == 0:
		return model.QueueNoGrant
	case !w.QueueWrite.Allows(fw.Queue) || !model.QueueFormRe.MatchString(fw.Queue):
		return model.QueueNotListed
	case fw.Inputs, fw.Key != "", fw.Retire, fw.Keep, fw.Unarchive, len(fw.Unset) > 0, len(fw.Expect) > 0, len(fw.ExpectAbsent) > 0, len(fw.Set) != 1:
		return model.QueueBadShape
	}
	key, entry := queueEntry(fw)
	var e struct {
		PraxisID string `json:"praxis_id"`
		Kind     string `json:"kind"`
		State    string `json:"state"`
	}
	_ = json.Unmarshal(entry, &e) // not an object: no praxis id, refused below
	if !model.PraxisIDRe.MatchString(e.PraxisID) || e.Kind != "work" || e.State != "posted" {
		return model.QueueBadEntry
	}
	if key != model.QueueEntryKey(e.PraxisID) {
		return model.QueueBadKey // the key is the praxis id's (two words, contract v0): never another entry
	}
	return ""
}

// queuePatch is the commit of one entry on a queue form holding cur: the
// whole queue object with the entry added (every other entry as it was), or
// nothing when the key is taken (exists: the same praxis id; collision:
// another) or the form's queue is not an object.
func queuePatch(cur map[string]json.RawMessage, key string, entry json.RawMessage) (map[string]json.RawMessage, string) {
	q := map[string]json.RawMessage{}
	if raw, ok := cur["queue"]; ok {
		if err := json.Unmarshal(raw, &q); err != nil || q == nil {
			return nil, model.QueueRefused + model.QueueBadForm
		}
	}
	id := strings.TrimPrefix(key, "queue.")
	if old, taken := q[id]; taken {
		if model.QueueEntryPraxisID(old) == model.QueueEntryPraxisID(entry) {
			return nil, model.QueueExists
		}
		return nil, model.QueueRefused + model.QueueCollision
	}
	q[id] = entry
	return map[string]json.RawMessage{"queue": model.MustJSON(q)}, model.QueueLanded
}
