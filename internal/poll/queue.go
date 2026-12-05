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
//
// The core is the only check between the plugin process and another seat's
// form (review r1 B1): it stores the entry re-encoded from the exact-case
// whitelisted fields alone (model.QueueEntryFields), each of its type,
// never the plugin's bytes, at most QueueEntryMax of them, and at most
// QueueMaxPerReply entries per reply.

// writeQueue lands one queue write (the n-th of its reply, from 1) and records its result.
func (p *Poller) writeQueue(ctx context.Context, w *model.Critic, fw plugin.FormWrite, n int) {
	key, raw := queueEntry(fw)
	id := model.QueueEntryPraxisID(raw)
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
	if n > model.QueueMaxPerReply {
		record(model.QueueRefused + model.QueueOverCap)
		return
	}
	entry, why := queueCheck(w, fw)
	if why != "" {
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

// queueCheck is the entry the core stores for a queue write, re-encoded from
// its whitelisted fields, or why the write may not land: the trusted grant
// lists its form, it targets nothing else, and its one entry is a posted
// work entry of known fields and types, within the size bound, under the key
// its praxis id derives.
func queueCheck(w *model.Critic, fw plugin.FormWrite) (json.RawMessage, string) {
	switch {
	case w.QueueWrite == nil || len(w.QueueWrite.Forms) == 0:
		return nil, model.QueueNoGrant
	case !w.QueueWrite.Allows(fw.Queue) || !model.QueueFormRe.MatchString(fw.Queue):
		return nil, model.QueueNotListed
	case fw.Inputs, fw.Key != "", fw.Retire, fw.Keep, fw.Unarchive, len(fw.Unset) > 0, len(fw.Expect) > 0, len(fw.ExpectAbsent) > 0, len(fw.Set) != 1:
		return nil, model.QueueBadShape
	}
	key, raw := queueEntry(fw)
	var in map[string]json.RawMessage
	_ = json.Unmarshal(raw, &in) // not an object: no fields, so no praxis id: refused below
	e := map[string]any{}
	for k, v := range in {
		val, ok := queueValue(model.QueueEntryFields[k], v) // exact case: "Kind" is not "kind"; unknown: no type
		if !ok {
			return nil, model.QueueBadField
		}
		e[k] = val
	}
	pid, _ := e["praxis_id"].(string)
	if !model.PraxisIDRe.MatchString(pid) || e["kind"] != "work" || e["state"] != "posted" {
		return nil, model.QueueBadEntry
	}
	if key != model.QueueEntryKey(pid) {
		return nil, model.QueueBadKey // the key is the praxis id's (two words, contract v0): never another entry
	}
	stored := json.RawMessage(model.LiteralJSON(e)) // a title's < or & as written: no growth past the bound
	if len(stored) > model.QueueEntryMax {
		return nil, model.QueueTooBig
	}
	return stored, ""
}

// queueValue decodes one entry value of type typ ("string" or "integer"), ok false for any other shape.
func queueValue(typ string, v json.RawMessage) (any, bool) {
	if string(v) == "null" { // decodes as the zero value: never a field's value
		return nil, false
	}
	switch typ {
	case "string":
		var s string
		if json.Unmarshal(v, &s) != nil {
			return nil, false
		}
		return s, true
	case "integer":
		var i int64
		if json.Unmarshal(v, &i) != nil {
			return nil, false // a fraction, an exponent or out of range
		}
		return i, true
	}
	return nil, false
}

// queuePatch is the commit of one entry on a queue form holding cur: the
// whole queue object with the entry added (every other entry as it was), or
// nothing when the form is not a v0 queue form (its queue-contract), the key
// is taken (exists: the same praxis id; collision: another) or the form's
// queue is not an object.
func queuePatch(cur map[string]json.RawMessage, key string, entry json.RawMessage) (map[string]json.RawMessage, string) {
	var contract struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(cur["queue-contract"], &contract) // none, or not an object: no version
	if contract.Version != "v0" {
		return nil, model.QueueRefused + model.QueueBadForm
	}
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
	return map[string]json.RawMessage{"queue": json.RawMessage(model.LiteralJSON(q))}, model.QueueLanded // every entry as written: no HTML escaping
}
