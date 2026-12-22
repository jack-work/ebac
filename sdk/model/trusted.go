package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Trusted is what only ebac's own configuration (the system flake renders
// /etc/ebac/config.json; key "trusted") may set: where a critic's forge host,
// keel URL and token command, clone, worktree root and notes point. A
// critic's FORM is writable by its seats and studiers, so the values stored
// there are ignored and flagged (a review finding): a
// form token_cmd is never executed, a form host never chooses the credential.
type Trusted struct {
	// ForgeHosts are the hosts a critic may name; the first is the default.
	// None is built in.
	ForgeHosts []string          `json:"forge_hosts"`
	ForgeCreds map[string]string `json:"forge_creds,omitempty"`
	// Critics are the per-critic trusted values, keyed by the critic's ROLE
	// FORM id (@...): never by its name, which lives in the seat-writable
	// critic key (review 5fd38 #1: a seat could rename itself onto another
	// critic's profile).
	Critics map[string]TrustedCritic `json:"critics,omitempty"`
	// BandHubSocket is the hub socket every band-hub critic reads (a form
	// value would unhide another socket in the plugin's sandbox: review
	// e025e175 M1).
	BandHubSocket string `json:"band_hub_socket,omitempty"`
	// FigaroSegmentSize is the figaro daemon's store segment_size in bytes
	// (figaro config [store] segment_size; 0: figaro's default, 2 MiB). A
	// form's whole state is written at the head of every log segment, so the
	// form budget is derived from it (FormStateBudget).
	FigaroSegmentSize int    `json:"figaro_segment_size,omitempty"`
	PraxisSignature   string `json:"praxis_signature,omitempty"`
	// OperatorSender is the owner's Teams sender id (8:orgid:<guid>), what
	// "operator" in a trigger rule means.
	OperatorSender string `json:"operator_sender,omitempty"`
}

// DefaultFigaroSegmentSize is figaro's own default segment_size (2 MiB).
const DefaultFigaroSegmentSize = 2 * 1024 * 1024

// FormStateBudget is the most a form's whole state may hold: 3/32 of the
// figaro segment (2 MiB, figaro's default, gives 192 KiB, the budget since
// jack-work/figaro#44; an 8 MiB segment gives 768 KiB). A non-positive segment
// is figaro's default.
func FormStateBudget(segmentSize int) int {
	if segmentSize <= 0 {
		segmentSize = DefaultFigaroSegmentSize
	}
	return segmentSize / 32 * 3
}

// TrustedCritic is one critic's trusted values (all optional).
type TrustedCritic struct {
	KeelURL      string   `json:"keel_url,omitempty"`
	TokenCmd     []string `json:"token_cmd,omitempty"`
	Clone        string   `json:"clone,omitempty"`
	WorktreeRoot string   `json:"worktree_root,omitempty"`
	Notes        string   `json:"notes,omitempty"`
	// Authority is the critic's authority (#11); nil: ebac's own record made
	// at creation, else none (the critic is not run).
	Authority *Authority `json:"authority,omitempty"`
}

func DefaultTrusted() Trusted {
	return Trusted{BandHubSocket: DefaultBandHubSocket}
}

var ErrNoForgeHost = errors.New("no forge host is configured, so nothing was read from or written to the forge")

func NoForgeHost(help string) error {
	if help == "" {
		return ErrNoForgeHost
	}
	return fmt.Errorf("%w: %s", ErrNoForgeHost, help)
}

func (t Trusted) CredHost() string {
	for _, h := range t.ForgeHosts {
		if h != AnonymousHost && t.CredOf(h) == CredBandCred {
			return h
		}
	}
	return ""
}

// DefaultBandHubSocket is band-hub's metadata socket (bandstate.DefaultSocket).
const DefaultBandHubSocket = "/run/band-hub/sock"

// TrustedConfigPath is ebac's configuration file.
const TrustedConfigPath = "/etc/ebac/config.json"

// LoadTrusted reads the "trusted" key of path; a missing file or key is the
// defaults, an unreadable file an error (callers fail closed on it).
func LoadTrusted(path string) (Trusted, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultTrusted(), nil
	}
	if err != nil {
		return Trusted{}, err
	}
	var f struct {
		Trusted *Trusted `json:"trusted"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return Trusted{}, fmt.Errorf("%s: %w", path, err)
	}
	if f.Trusted == nil {
		return DefaultTrusted(), nil
	}
	if f.Trusted.BandHubSocket == "" {
		f.Trusted.BandHubSocket = DefaultBandHubSocket
	}
	if err := f.Trusted.checkForgeCreds(); err != nil {
		return Trusted{}, fmt.Errorf("%s: %w", path, err)
	}
	if s := f.Trusted.OperatorSender; s != "" && !teamsSender.MatchString(s) {
		return Trusted{}, fmt.Errorf("%s: operator_sender %q: want a Teams sender id (8:orgid:<guid>)", path, s)
	}
	if strings.ContainsFunc(f.Trusted.PraxisSignature, unicode.IsControl) {
		return Trusted{}, fmt.Errorf("%s: praxis_signature must be one line with no control characters", path)
	}
	return *f.Trusted, nil
}

var teamsSender = regexp.MustCompile(`^(?i)8:orgid:[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

const (
	CredBandCred  = "band-cred"
	CredAnonymous = "anonymous"
	AnonymousHost = "github.com"
)

func (t Trusted) checkForgeCreds() error {
	for host, kind := range t.ForgeCreds {
		if !slices.Contains(t.ForgeHosts, host) {
			return fmt.Errorf("forge_creds names %q, which is not in forge_hosts", host)
		}
		switch kind {
		case CredBandCred:
		case CredAnonymous:
			if host != AnonymousHost {
				return fmt.Errorf("forge_creds: %q may not be read anonymously (only %s)", host, AnonymousHost)
			}
		default:
			return fmt.Errorf("forge_creds: %q has an unknown credential kind %q (%s or %s)", host, kind, CredBandCred, CredAnonymous)
		}
	}
	return nil
}

func (t Trusted) CredOf(host string) string {
	if k := t.ForgeCreds[host]; k != "" {
		return k
	}
	return CredBandCred
}

// Apply replaces w's trusted fields with t's and returns the names of the
// fields whose FORM value was set and differs (ignored; ebac ls flags them).
// A form host on the allowlist is kept; any other is replaced by the default.
func (t Trusted) Apply(w *Critic) []string {
	var ignored []string
	note := func(name string, formSet bool) {
		if formSet {
			ignored = append(ignored, name)
		}
	}
	if w.Host != "" && !slices.Contains(t.ForgeHosts, w.Host) {
		note("host", true)
		w.Host = ""
	}
	if w.Host == "" && len(t.ForgeHosts) > 0 && !nonForge(w) {
		w.Host = t.ForgeHosts[0]
	}
	cred := ""
	if w.Host != "" && t.CredOf(w.Host) == CredAnonymous {
		cred = CredAnonymous
	}
	note("forge_cred", w.ForgeCred != "" && w.ForgeCred != cred)
	w.ForgeCred = cred
	tc := t.Critics[w.FormID]
	if k := w.Keel; k != nil {
		note("keel.url", k.URL != "" && k.URL != tc.KeelURL)
		note("keel.token_cmd", len(k.TokenCmd) > 0 && !slices.Equal(k.TokenCmd, tc.TokenCmd))
		k.URL, k.TokenCmd = tc.KeelURL, slices.Clone(tc.TokenCmd)
	}
	if b := w.Branches; b != nil {
		note("keel_branches.url", b.URL != "" && b.URL != tc.KeelURL)
		note("keel_branches.token_cmd", len(b.TokenCmd) > 0 && !slices.Equal(b.TokenCmd, tc.TokenCmd))
		b.URL, b.TokenCmd = tc.KeelURL, slices.Clone(tc.TokenCmd)
	}
	if wt := w.Worktree; wt != nil {
		note("worktree.clone", wt.Clone != "" && wt.Clone != tc.Clone)
		note("worktree.root", wt.Root != "" && wt.Root != tc.WorktreeRoot)
	}
	w.Worktree = nil
	if tc.Clone != "" || tc.WorktreeRoot != "" {
		w.Worktree = &Worktree{Clone: tc.Clone, Root: tc.WorktreeRoot}
	}
	note("notes", w.Notes != "" && w.Notes != tc.Notes)
	w.Notes = tc.Notes
	if b := w.Band; b != nil {
		note("band_hub.socket", b.Socket != "" && b.Socket != t.BandHubSocket)
		b.Socket = t.BandHubSocket
	}
	if rw := w.Releases; rw != nil {
		note("releases_watch.api", rw.API != "")
		rw.API = "" // the public api.github.com (review 5fd38 #3)
	}
	note("figaro_socket", w.FigaroSock != "")
	w.FigaroSock = ""
	return ignored
}

// nonForge: sources that read no forge (their host stays empty).
func nonForge(w *Critic) bool {
	switch w.SourceName() {
	case "teams-chat", SourceTeamsLive, "keel-threads", SourceKeelBranches, SourceRoster:
		return true
	}
	return false
}

// IgnoredNote is the ebac ls flag for ignored form fields.
func IgnoredNote(fields []string) string {
	return "form config ignored: " + strings.Join(fields, ",")
}

// Strip blanks the trusted fields of a critic about to be written to its
// form: they come from the configuration on every load, and the form is
// seat-readable (review 5fd38 #4). Host stays (allowlisted, not a secret).
func Strip(w *Critic) {
	if k := w.Keel; k != nil {
		k.URL, k.TokenCmd, k.Writers = "", nil, nil
	}
	if b := w.Branches; b != nil {
		b.URL, b.TokenCmd = "", nil
	}
	if b := w.Band; b != nil {
		b.Socket = ""
	}
	if r := w.Releases; r != nil {
		r.API = ""
	}
	w.Worktree, w.Notes, w.FigaroSock, w.ForgeCred = nil, "", "", ""
	if g := w.GHWrite; g != nil {
		g.PRBodySchemas = nil // trusted, and large: never on the seat-readable form
	}
}
