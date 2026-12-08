package ghcache

import (
	"encoding/json"
	"time"

	"github.com/jack-work/ebac/sdk/plugin"
)

// August merge signal (praxis -> confession -> re-praxis): when a PR is first seen MERGED and it fixes (or is
// part of) an issue that carries praxis keys, the cache posts ONE work entry on that issue's praxis.queue form:
// the queue's owner claims it and runs `praxis issue confess <issue> --pr <pr>`, then repraxis. The write goes
// through the #165 grant (set-if-absent by praxis id, at most QueueMaxPerDay a form a day). The cache writes no
// GitHub text here. An issue with no queue gets an alarm on the PR's form instead.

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
	QState string          `json:"qstate,omitempty"` // "" asked, done, refused
	QWhy   string          `json:"qwhy,omitempty"`
}

// mergedPR is a PR this round's deep read saw MERGED.
type mergedPR struct {
	Repo, URL string
	N         int
	Issues    []int // fixes, then part_of, deduped, at most MaxConfessIssues
}

// ConfessID (RED stub).
func ConfessID(repo string, pr, issue int) string { return "" }

// mergedIssues (RED stub).
func mergedIssues(fixes []int, body string) []int { return nil }

// confessRound (RED stub: posts nothing).
func confessRound(merged []mergedPR, praxisOf func(repo string, n int) (json.RawMessage, bool), st *State, critic, maintainer string,
	results map[string]string, now time.Time) ([]plugin.FormWrite, map[string]string) {
	return nil, nil
}
