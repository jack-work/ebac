package ghcache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// August merge signal (praxis -> confession -> re-praxis): when a PR is first seen MERGED and it fixes (or is
// part of) an issue that carries praxis keys, the cache posts ONE work entry on that issue's praxis.queue form:
// the queue's owner claims it and runs `praxis issue confess <issue> --pr <pr>`, then repraxis. The write goes
// through the #165 grant (set-if-absent by praxis id, at most QueueMaxPerDay a form a day). The cache writes no
// GitHub text here. An issue with no queue gets a register alarm instead (sync.alarm.confess.pr-<pr>-issue-<issue>),
// raised again every round (the register's alarms are rebuilt each round) until the ask leaves the state.

// MaxConfessIssues bounds the issues one merged PR posts entries for.
const MaxConfessIssues = 10

// ConfessKeep is how long a finished ask stays in the cache's state (it dedupes a re-read of the same merge).
const ConfessKeep = 14 * 24 * time.Hour

// AlarmConfess is the PR form's alarm for an issue whose confession entry could not be posted.
const AlarmConfess = "confess"

// ConfessAsk is one (merged PR, issue) work entry (State.Confess, by the entry's praxis id).
type ConfessAsk struct {
	At     time.Time       `json:"at"`
	Repo   string          `json:"repo"`
	PR     int             `json:"pr"`
	Issue  int             `json:"issue"`
	Queue  string          `json:"queue"`
	Entry  json.RawMessage `json:"entry"`
	QState string          `json:"qstate,omitempty"` // "" asked, done, refused, no-queue (never written)
	QWhy   string          `json:"qwhy,omitempty"`
}

// mergedPR is a PR this round's deep read saw MERGED.
type mergedPR struct {
	Repo, URL string
	N         int
	Issues    []int // fixes, then part_of, deduped, at most MaxConfessIssues
}

// ConfessID is the work entry's praxis id for (repo, pr, issue): 12 hex, the same on every round.
func ConfessID(repo string, pr, issue int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("confess/%s#%d/#%d", strings.ToLower(repo), pr, issue)))
	return hex.EncodeToString(sum[:])[:12]
}

// mergedIssues are the issue numbers a merged PR names: its closing references, its body's fixes, then its part-of links.
func mergedIssues(fixes []int, body string) []int {
	var p Parsed
	ParseBody(&p, body)
	seen := map[int]bool{}
	var out []int
	for _, n := range append(append(append([]int{}, fixes...), p.Links.Fixes...), p.Links.PartOf...) {
		if n <= 0 || seen[n] || len(out) >= MaxConfessIssues {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// confessRound turns the round's merged PRs into work entries and follows the asks already made: an ask the core
// answered landed or exists is done, refused is kept with its reason (an alarm line), unanswered is written again.
// praxisOf reads an issue's praxis group from the cache's forms. It returns the queue writes and the register's
// alarms (sync.alarm.confess.<field>: field pr-<pr>-issue-<issue> -> detail).
func confessRound(merged []mergedPR, praxisOf func(repo string, n int) (json.RawMessage, bool), st *State, critic, maintainer string,
	results map[string]string, now time.Time) ([]plugin.FormWrite, map[string]string) {
	var writes []plugin.FormWrite
	notes := map[string]string{}
	note := func(pr, issue int, detail string) { notes[fmt.Sprintf("pr-%d-issue-%d", pr, issue)] = detail }
	if st.Confess == nil {
		st.Confess = map[string]*ConfessAsk{}
	}
	asked := map[string]bool{}
	for _, m := range merged {
		for _, n := range m.Issues {
			id := ConfessID(m.Repo, m.N, n)
			if st.Confess[id] != nil {
				continue
			}
			raw, ok := praxisOf(m.Repo, n)
			if !ok || !hasPraxis(raw) {
				continue // not an August issue (or not held): nothing to confess
			}
			var px map[string]any
			if err := json.Unmarshal(raw, &px); err != nil {
				continue
			}
			queue, _ := px["queue"].(string)
			if !model.QueueFormRe.MatchString(queue) {
				// kept in the state (never written) so its alarm is raised again every round, like a refused one
				st.Confess[id] = &ConfessAsk{At: now, Repo: m.Repo, PR: m.N, Issue: n, QState: "no-queue"}
				asked[id] = true
				continue
			}
			e := map[string]any{"kind": "work", "state": "posted", "state_at": now.UTC().Format(time.RFC3339),
				"title":     cut(fmt.Sprintf("confess #%d after PR #%d merged", n, m.N), QueueTextMax),
				"praxis_id": id, "issue": n, "url": m.URL, "repo": m.Repo,
				"source":       fmt.Sprintf("%s praxis confess: %s#%d merged, names %s#%d (praxis id %s)", critic, m.Repo, m.N, m.Repo, n, id),
				"owner":        maintainer,
				"requested_by": fmt.Sprintf("%s for %s (praxis confess)", critic, maintainer),
				"priority":     QueuePriority, "by": "sync",
				"acceptance": cut(fmt.Sprintf("praxis issue confess %d --pr %d --changed-from <the merge's changed paths>, then praxis issue repraxis", n, m.N), QueueTextMax)}
			a := &ConfessAsk{At: now, Repo: m.Repo, PR: m.N, Issue: n, Queue: queue, Entry: mustJSON(e)}
			st.Confess[id] = a
			asked[id] = true
			writes = append(writes, plugin.FormWrite{Queue: queue, Set: map[string]json.RawMessage{model.QueueEntryKey(id): a.Entry}})
		}
	}
	ids := make([]string, 0, len(st.Confess))
	for id := range st.Confess {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		a := st.Confess[id]
		if a.QState == "done" || a.QState == "refused" || a.QState == "no-queue" {
			if now.Sub(a.At) > ConfessKeep {
				delete(st.Confess, id)
			}
			continue
		}
		if asked[id] {
			continue // written this round
		}
		res := results[id]
		switch {
		case res == model.QueueLanded || res == model.QueueExists:
			a.QState = "done"
		case strings.HasPrefix(res, model.QueueRefused):
			a.QState, a.QWhy = "refused", strings.TrimPrefix(res, model.QueueRefused)
		default:
			writes = append(writes, plugin.FormWrite{Queue: a.Queue, Set: map[string]json.RawMessage{model.QueueEntryKey(id): a.Entry}})
		}
	}
	for _, id := range ids {
		if a := st.Confess[id]; a != nil && a.QState == "no-queue" {
			note(a.PR, a.Issue, fmt.Sprintf("PR #%d merged and names August issue #%d, which has no praxis.queue: "+
				"no confession entry was posted; post one by hand (praxis issue confess %d --pr %d)", a.PR, a.Issue, a.Issue, a.PR))
		}
		if a := st.Confess[id]; a != nil && a.QState == "refused" {
			note(a.PR, a.Issue, fmt.Sprintf("the confession entry for #%d on %s was refused (%s): %s",
				a.Issue, a.Queue, a.QWhy, queueDetail(a.QWhy)))
		}
	}
	return writes, notes
}
