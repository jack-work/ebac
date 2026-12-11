package keel

import (
	"encoding/json"
	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"github.com/jack-work/ebac/sdk/model"
	"sort"
	"strings"
	"unicode"
)

// Reviews on keel: a reviewer pool posts findings (new threads on the doc),
// the author answers (replies, resolves), and each reviewer records a
// verdict on the critic's role form. The critic derives review_state.
//
//	review              {"doc", "ref", "head", "reviewers", ...}   written by `ebac review` only (stamped)
//	verdict.<role>      {"verdict", "ref", "rev", "at", "by_aria", "stamp"}   written by `ebac verdict` only (stamped)
//	review_state        written by the critic (below)
//
// A review is of a change: the doc at the head of the review's ref. review_state
// is "pass" only when the ref's current head is known, every required
// reviewer's verdict is pass at that head on that ref, and no thread on the doc
// is open; "changes" when any required reviewer says changes at the current
// head; else
// "waiting", naming what is missing. Required reviewers are review.reviewers,
// which must be named (no reviewers: never pass).

const ()

type (
	ReviewConfig = model.KeelReviewConfig
	Verdict      = model.KeelVerdict
)

var (
	ConfigStampFields = model.KeelConfigStampFields
	StampFields       = model.KeelVerdictStampFields
)

// CheckKey carries, from the core to the plugin, the core's verification
// of the review key and of each named reviewer's verdict (a request key,
// never on the form): the plugin never sees the stamp key.
const CheckKey = model.KeelReviewCheckKey

type ReviewState struct {
	State string `json:"state"`         // pass | changes | waiting
	Doc   string `json:"doc"`           // the reviewed path
	Ref   string `json:"ref"`           // the reviewed change's ref
	Rev   string `json:"rev,omitempty"` // the ref's current head ("" = unknown)
	// RevChecked is false when the ref's head could not be learned: the
	// state is then never pass (fails closed), whatever the verdicts say.
	RevChecked bool     `json:"rev_checked"`
	Open       int      `json:"open"`                 // open threads on the doc
	Missing    []string `json:"missing,omitempty"`    // required reviewers with no verdict
	Stale      []string `json:"stale,omitempty"`      // verdicts at another head or ref
	Pending    []string `json:"pending,omitempty"`    // verdict "comment": no decision yet
	ChangesBy  []string `json:"changes_by,omitempty"` // verdict "changes" at the current revision
	Invalid    []string `json:"invalid,omitempty"`    // a verdict value that is none of the three
	// Unstamped verdicts were not written by `ebac verdict` (set by hand, or
	// edited since): they count as missing.
	Unstamped []string `json:"unstamped,omitempty"`
	// ConfigUnstamped: the review key was not written by `ebac review` (or
	// was edited since): never pass.
	ConfigUnstamped bool `json:"config_unstamped,omitempty"`
}

// reviewState derives the state; index is the round's threads index.
func reviewState(cfg ReviewConfig, cfgStamped bool, verdicts map[string]Verdict, index map[string]IndexEntry, rev string, stamped func(role string, v Verdict) bool) ReviewState {
	st := ReviewState{Doc: cfg.Doc, Ref: cfg.Ref, Rev: rev, RevChecked: rev != "", ConfigUnstamped: !cfgStamped}
	for _, e := range index {
		if e.Path == cfg.Doc && !e.Resolved {
			st.Open++
		}
	}
	// The pool is named: never derived from whichever verdicts are present,
	// so a removed or hand-set verdict cannot shrink it.
	required := append([]string(nil), cfg.Reviewers...)
	sort.Strings(required)
	for _, r := range required {
		v, ok := verdicts[r]
		switch {
		case !ok:
			st.Missing = append(st.Missing, r)
		case !stamped(r, v):
			st.Unstamped = append(st.Unstamped, r)
		case st.RevChecked && (v.Rev != rev || v.Ref != cfg.Ref):
			st.Stale = append(st.Stale, r)
		case v.Verdict == "pass":
		case v.Verdict == "changes":
			st.ChangesBy = append(st.ChangesBy, r)
		case v.Verdict == "comment":
			st.Pending = append(st.Pending, r)
		default:
			st.Invalid = append(st.Invalid, r)
		}
	}
	switch {
	case len(st.ChangesBy) > 0:
		st.State = "changes"
	case st.RevChecked && cfgStamped && len(required) > 0 && st.Open == 0 && len(st.Missing)+len(st.Unstamped)+len(st.Stale)+len(st.Pending)+len(st.Invalid) == 0:
		st.State = "pass"
	default:
		st.State = "waiting"
	}
	return st
}

// readReview parses the holder's review key and the reviewers' verdicts.
// ok is false when there is no review configured (no doc).
func readReview(keys map[string]json.RawMessage) (cfg ReviewConfig, verdicts map[string]Verdict, ok bool, err error) {
	raw := keys[keelcfg.ReviewKey]
	if len(raw) == 0 || string(raw) == "null" {
		return cfg, nil, false, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.Doc == "" {
		if err == nil {
			err = errNoDoc
		}
		return cfg, nil, false, err
	}
	if strings.ContainsFunc(cfg.Doc, unicode.IsControl) {
		return cfg, nil, false, errControlDoc
	}
	if cfg.Ref == "" {
		return cfg, nil, false, errNoRef
	}
	if err := model.KeelReviewRefOK(cfg.Ref); err != nil {
		return cfg, nil, false, reviewErr("review: " + err.Error())
	}
	verdicts = map[string]Verdict{}
	if v := keys[keelcfg.VerdictKey]; len(v) > 0 && string(v) != "null" {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(v, &m); err != nil {
			return cfg, nil, false, err
		}
		for role, b := range m {
			var vd Verdict
			if json.Unmarshal(b, &vd) != nil {
				vd = Verdict{Verdict: "unreadable"}
			}
			verdicts[role] = vd
		}
	}
	return cfg, verdicts, true, nil
}

type reviewErr string

func (e reviewErr) Error() string { return string(e) }

const (
	errNoDoc      = reviewErr(`review: want {"doc": "<path>"}`)
	errControlDoc = reviewErr("review: the doc holds a control character")
	errNoRef      = reviewErr("review: no ref; re-run ebac review --ref <ref of the change>")
)

func (st ReviewState) why(threadsKnown bool) string {
	var parts []string
	add := func(label string, roles []string) {
		if len(roles) > 0 {
			parts = append(parts, label+" "+strings.Join(oneLine(roles), ", "))
		}
	}
	add("changes by", st.ChangesBy)
	add("missing", st.Missing)
	add("stale", st.Stale)
	add("comment from", st.Pending)
	add("invalid from", st.Invalid)
	add("unstamped from", st.Unstamped)
	if st.ConfigUnstamped {
		parts = append(parts, "review key unstamped")
	}
	if !threadsKnown {
		parts = append(parts, "threads unread")
	}
	return strings.Join(parts, "; ")
}

func oneLine(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = model.FirstLine(n)
	}
	return out
}
