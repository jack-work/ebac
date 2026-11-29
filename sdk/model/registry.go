package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
)

// Registration is one critic declared in ebac's configuration (the system
// flake's services.ebac renders /etc/ebac/config.json key "registrations";
// rework step 3): its role form and its critic key as declared.
type Registration struct {
	Form   string          `json:"form"`
	Critic json.RawMessage `json:"critic"`
	// Live side only (#88): Seat are the live PRs its seat added
	// (runtime.pr_origin seat), Closed the declared PRs a round pruned closed
	// or found gone (runtime.declared_closed). Neither is a difference.
	Seat   []string `json:"-"`
	Closed []string `json:"-"`
}

// LoadRegistrations reads the "registrations" key of path. declared is false
// when the file or the key is absent (nothing declared yet: no critic is
// flagged undeclared); an unreadable file is an error.
func LoadRegistrations(path string) (regs map[string]Registration, declared bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var f struct {
		Registrations map[string]Registration `json:"registrations"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	return f.Registrations, f.Registrations != nil, nil
}

// UndeclaredNote is the ebac ls health of a live critic the configuration
// does not declare (step 3 flags it; a later switch archives it).
const UndeclaredNote = "undeclared: not in ebac's configuration (services.ebac)"

// CheckRegistrations is `ebac config check`: one line per difference between
// the declared critics and the live ones (live: name -> role form id and its
// critic key as stored). No lines = the configuration generates exactly the
// live set.
func CheckRegistrations(regs map[string]Registration, live map[string]Registration) []string {
	var out []string
	for name, r := range regs {
		l, ok := live[name]
		if !ok {
			out = append(out, fmt.Sprintf("%s: declared (form %s) but no live critic", name, r.Form))
			continue
		}
		if l.Form != r.Form {
			out = append(out, fmt.Sprintf("%s: form %s declared, %s live", name, r.Form, l.Form))
		}
		for _, k := range diffKeys(r.Critic, l.Critic) {
			if k == "prs" && !prsDiffer(r.Critic, l.Critic, l.Seat, l.Closed) {
				continue
			}
			out = append(out, fmt.Sprintf("%s: critic.%s differs", name, k))
		}
	}
	for name, l := range live {
		if _, ok := regs[name]; !ok {
			out = append(out, fmt.Sprintf("%s: live (form %s) but undeclared", name, l.Form))
		}
	}
	sort.Strings(out)
	return out
}

// prsDiffer: the live critic's PRs differ from the declared ones (#88), not
// counting the live PRs its seat added nor the declared PRs a round pruned
// closed (RemovablePRs names those). Everything else is compared as diffKeys
// does (the decoded PRs, re-encoded).
func prsDiffer(declared, live json.RawMessage, seat, closed []string) bool {
	var d, l Critic
	_ = json.Unmarshal(declared, &d)
	_ = json.Unmarshal(live, &l)
	var want, have []PRRef
	for _, p := range d.PRs {
		if !slices.Contains(closed, string(p.Key())) {
			want = append(want, p)
		}
	}
	for _, p := range l.PRs {
		if !slices.Contains(seat, string(p.Key())) {
			have = append(have, p)
		}
	}
	if len(want) == 0 && len(have) == 0 {
		return false
	}
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(have)
	return !bytes.Equal(a, b)
}

// RemovablePRs are the declared PRs a live critic recorded closed (#88): they
// are no drift (never added back), but the configuration can drop them. One
// line each, sorted.
func RemovablePRs(regs map[string]Registration, live map[string]Registration) []string {
	var out []string
	for name, r := range regs {
		l, ok := live[name]
		if !ok {
			continue
		}
		var d Critic
		_ = json.Unmarshal(r.Critic, &d)
		for _, p := range d.PRs {
			if k := string(p.Key()); slices.Contains(l.Closed, k) {
				out = append(out, fmt.Sprintf("%s: declared pr %s is closed: removable from the configuration", name, k))
			}
		}
	}
	sort.Strings(out)
	return out
}

// diffKeys names the top-level keys whose values differ in the critic ebac
// would DECODE from each side (review 7d507c69): both are decoded into a
// Critic and re-encoded, so Go's case-insensitive key matching, duplicate
// keys and zero values are judged exactly as ebac sees them, and a non-zero
// value on one side always differs.
func diffKeys(a, b json.RawMessage) []string {
	ma, mb := canonical(a), canonical(b)
	keys := map[string]bool{}
	for k := range ma {
		keys[k] = true
	}
	for k := range mb {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if !bytes.Equal(ma[k], mb[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// canonical is a critic key as ebac decodes it, re-encoded by top-level key.
func canonical(raw json.RawMessage) map[string]json.RawMessage {
	var c Critic
	_ = json.Unmarshal(raw, &c)
	b, _ := json.Marshal(c)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	return m
}
