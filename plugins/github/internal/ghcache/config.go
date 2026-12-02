// Package ghcache is the GitHub cache, slice 1 (the PR read side), source
// github-cache in ebac-gh. The register is the critic's own role form: the
// holder edits config ({repos, rules, ttl}); the plugin derives track (one
// object: the index of tracked PRs). Each tracked PR is one child form
// ebac-<critic>-<repo>-pr-<n> holding gh (GitHub's state), parsed (what the
// parsers derive from it) and sync (version, cost, errors). A round reads
// pull heads over ls-refs (0 quota), then one lean aliased marks query, then
// a deep aliased read of only the PRs whose marks moved.
package ghcache

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gluck/ebac/sdk/model"
)

// Tier cadences: how often a tracked PR's marks are read (DESIGN 4).
const (
	// FrontEvery: our own open PRs (#107 front-load), read every tick.
	FrontEvery = 2 * time.Minute
	HotEvery   = 5 * time.Minute
	WarmEvery  = 30 * time.Minute
	ColdEvery  = 6 * time.Hour
	// UnknownEvery: a PR GitHub keeps at UNKNOWN mergeability is read deep
	// at most this often (its marks do not move while it stays UNKNOWN).
	UnknownEvery = time.Hour
)

// DeepEpoch numbers what a deep read carries into a form: raise it when the
// deep read gains a field a form needs (1: #71ee GitHub's review decision and
// latest opinionated reviews; 2: #116 review threads past the first 50, paged). An
// entity last read deep at a lower epoch is read deep once more (why "epoch"),
// so a PR whose marks never move still gains the field.
const DeepEpoch = 2

// RenderEpoch numbers what the praxis renderer writes to an issue: raise it
// when the render of unchanged praxis keys changes (1: #71dd the title). An
// issue judged at a lower epoch is read deep once and judged again (why
// "render", within the EpochPerRound slots): GitHub already holding the
// output settles it, another output is written Expect-guarded.
const RenderEpoch = 1

// EpochPerRound bounds the epoch re-reads of one round (one deep batch), so a
// raised epoch spreads its catch-up over rounds instead of one spike.
var EpochPerRound = DeepBatch

// DefaultClosedTTL is how long a closed, merged or no longer tracked PR keeps
// its form before it is retired (config.ttl.closed). One day, not DESIGN 1a's
// 7: one author closes ~200 PRs a week (example-org/example-repo, 2026-11-20), and every
// kept form counts against the core's MaxChildren.
const DefaultClosedTTL = 24 * time.Hour

// DefaultMax and MaxMax bound the forms the cache keeps (config.max). MaxMax
// is the core's MaxChildren: the core counts a reply's children AFTER its
// retires (internal/poll/forms.go), and the cache admits no more than max
// forms after a round, so max 100 never takes a reply past it. At 90 the live
// cache held 57 open issues of ours + 33 PRs and left 6 open PRs of ours
// untracked (#93r B3, 12-02).
const (
	DefaultMax = 80
	MaxMax     = model.MaxChildren
	// DefaultReserveOurs is config.reserve_ours unset (#71w): our created
	// issues (~400 B each) grew ~11 a day and stalled creates at the cap.
	DefaultReserveOurs = 30
)

// reserveOurs is config.reserve_ours, else DefaultReserveOurs, never past
// the cap.
func reserveOurs(c *Config) int {
	r := DefaultReserveOurs
	if c != nil && c.ReserveOurs != nil {
		r = *c.ReserveOurs
	}
	return min(r, maxForms(c))
}

// MaxRules bounds config.rules: each rule is at least one search alias.
const MaxRules = 10

// Config is the register's holder-edited config key.
type Config struct {
	Repos []string `json:"repos"`
	Rules []Rule   `json:"rules"`
	Max   int      `json:"max,omitempty"` // forms kept at most; 0 is DefaultMax
	// ReserveOurs is the part of Max that tracked PRs may not take (#71w):
	// PR tracking uses at most Max - ReserveOurs forms; the issues the cache
	// created and the creates waiting for a slot use the reserve and any free
	// slot. nil is DefaultReserveOurs.
	ReserveOurs *int `json:"reserve_ours,omitempty"`
	TTL         struct {
		Closed string `json:"closed,omitempty"` // a Go duration; "" is DefaultClosedTTL
	} `json:"ttl,omitzero"`
	// Maintainer, Scope, WriteFields and ApprovePRs are accepted and never
	// used: the cache writes and wakes only by ebac's trusted config,
	// and the core flags these in ebac ls (form config ignored).
	Maintainer  json.RawMessage `json:"maintainer,omitempty"`
	Scope       json.RawMessage `json:"scope,omitempty"`
	WriteFields json.RawMessage `json:"write_fields,omitempty"`
	ApprovePRs  json.RawMessage `json:"approve_prs,omitempty"`
}

// Rule tracks a PR when any of its selectors matches: an author, a label, a
// title tag, or an explicit number; and an issue by explicit number (Issues,
// #45). Repo, when set, scopes the rule to one of config.repos; explicit
// numbers need it (a number names a PR or an issue in one repo).
// Tier is front, hot (default), warm or cold.
type Rule struct {
	Repo     string   `json:"repo,omitempty"`
	Author   []string `json:"author,omitempty"`
	Label    []string `json:"label,omitempty"`
	TitleTag []string `json:"title_tag,omitempty"`
	PRs      []int    `json:"prs,omitempty"`
	Issues   []int    `json:"issues,omitempty"`
	Tier     string   `json:"tier,omitempty"`
}

var (
	// childKeyRe is the core's child key rule (internal/poll childKey).
	childKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
	repoRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	loginRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	// A label or title tag goes inside a quoted search term: no quote, no
	// backslash, no newline, at most 100 bytes.
	termRe = regexp.MustCompile(`^[^"\\\n\r]{1,100}$`)
)

// Every names a tier's cadence; ok is false for an unknown tier.
func Every(tier string) (time.Duration, bool) {
	switch tier {
	case "front":
		return FrontEvery, true
	case "hot", "":
		return HotEvery, true
	case "warm":
		return WarmEvery, true
	case "cold":
		return ColdEvery, true
	}
	return 0, false
}

// ParseConfig reads and checks the config key. Absent is an error: a cache
// with no repos tracks nothing and would retire every form.
func ParseConfig(raw json.RawMessage) (*Config, time.Duration, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, 0, fmt.Errorf("config: absent (want {repos, rules})")
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, 0, fmt.Errorf("config: %w", err)
	}
	if len(c.Repos) == 0 {
		return nil, 0, fmt.Errorf("config: no repos")
	}
	keys := map[string]string{}
	for _, r := range c.Repos {
		if !repoRe.MatchString(r) {
			return nil, 0, fmt.Errorf("config: repo %q is not owner/name", r)
		}
		k := repoKey(r)
		if ck := ChildKey(r, 9999999999); !childKeyRe.MatchString(ck) {
			return nil, 0, fmt.Errorf("config: repo %s gives child key %q, not [a-z0-9][a-z0-9-], 1-100", r, ck)
		}
		if other, ok := keys[k]; ok {
			return nil, 0, fmt.Errorf("config: repos %s and %s share the form name part %q", other, r, k)
		}
		keys[k] = r
	}
	if len(c.Rules) == 0 || len(c.Rules) > MaxRules {
		return nil, 0, fmt.Errorf("config: %d rules (want 1-%d)", len(c.Rules), MaxRules)
	}
	for i, r := range c.Rules {
		if len(r.Author)+len(r.Label)+len(r.TitleTag)+len(r.PRs)+len(r.Issues) == 0 {
			return nil, 0, fmt.Errorf("config: rule %d selects nothing", i)
		}
		if r.Repo != "" && keys[repoKey(r.Repo)] != r.Repo {
			return nil, 0, fmt.Errorf("config: rule %d: repo %q is not in repos", i, r.Repo)
		}
		if len(r.PRs) > 0 && r.Repo == "" {
			return nil, 0, fmt.Errorf("config: rule %d: prs need a repo", i)
		}
		if len(r.Issues) > 0 && r.Repo == "" {
			return nil, 0, fmt.Errorf("config: rule %d: issues need a repo", i)
		}
		if _, ok := Every(r.Tier); !ok {
			return nil, 0, fmt.Errorf("config: rule %d: tier %q (want front, hot, warm or cold)", i, r.Tier)
		}
		for _, a := range r.Author {
			if !loginRe.MatchString(a) {
				return nil, 0, fmt.Errorf("config: rule %d: author %q is not a login", i, a)
			}
		}
		for _, t := range append(append([]string{}, r.Label...), r.TitleTag...) {
			if !termRe.MatchString(t) {
				return nil, 0, fmt.Errorf("config: rule %d: term %q (1-100 bytes, no quote, backslash or newline)", i, t)
			}
		}
		for _, n := range r.PRs {
			if n <= 0 {
				return nil, 0, fmt.Errorf("config: rule %d: pr %d", i, n)
			}
		}
		for _, n := range r.Issues {
			if n <= 0 || slices.Contains(r.PRs, n) {
				return nil, 0, fmt.Errorf("config: rule %d: issue %d (a positive number, not also among prs)", i, n)
			}
		}
	}
	if c.Max == 0 {
		c.Max = DefaultMax
	}
	if c.Max < 1 || c.Max > MaxMax {
		return nil, 0, fmt.Errorf("config: max %d (want 1-%d)", c.Max, MaxMax)
	}
	if c.ReserveOurs != nil && (*c.ReserveOurs < 0 || *c.ReserveOurs > c.Max) {
		return nil, 0, fmt.Errorf("config: reserve_ours %d (want 0-%d, at most max)", *c.ReserveOurs, c.Max)
	}
	ttl := DefaultClosedTTL
	if c.TTL.Closed != "" {
		d, err := time.ParseDuration(c.TTL.Closed)
		if err != nil || d <= 0 {
			return nil, 0, fmt.Errorf("config: ttl.closed %q is not a positive duration", c.TTL.Closed)
		}
		ttl = d
	}
	return &c, ttl, nil
}

// repoKey is a repo's part of a child key: its name, lower case, every byte
// outside [a-z0-9-] a dash (example-org/example-repo -> example).
func repoKey(repo string) string {
	_, name, _ := strings.Cut(repo, "/")
	b := []byte(strings.ToLower(name))
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			b[i] = '-'
		}
	}
	return string(b)
}

// ChildKey is a tracked PR's child form key: <repo>-pr-<n> (the core names
// the form ebac-<critic>-<key>).
func ChildKey(repo string, n int) string { return fmt.Sprintf("%s-pr-%d", repoKey(repo), n) }

// IssueKey is a tracked issue's child form key: <repo>-issue-<n> (#45).
func IssueKey(repo string, n int) string { return fmt.Sprintf("%s-issue-%d", repoKey(repo), n) }

// KindPR and KindIssue are an entity's kind (gh.kind).
const (
	KindPR    = "pr"
	KindIssue = "issue"
)

// keyOf is the child key of an entity of kind.
func keyOf(kind, repo string, n int) string {
	if kind == KindIssue {
		return IssueKey(repo, n)
	}
	return ChildKey(repo, n)
}
