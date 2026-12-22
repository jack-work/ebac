package model

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// One row per trusted field: a form value is ignored and named; the trusted value (or none) is what the critic gets;
// a form value equal to the trusted one is not flagged. RED if any field reads from the form again.
func TestTrustedApplyIgnoresFormValues(t *testing.T) {
	tr := Trusted{ForgeHosts: []string{"example.ghe.com", "github.com"}, BandHubSocket: "/run/band-hub/sock", Critics: map[string]TrustedCritic{
		"@keel-ok": {KeelURL: "https://keel.example", TokenCmd: []string{"vault", "oauth", "get", "ebac"}},
		"@rev-ok":  {Clone: "/srv/clone", WorktreeRoot: "/srv/wt", Notes: "AGENTS.md"},
	}}
	cases := []struct {
		name    string
		w       Critic
		ignored string
		check   func(Critic) bool
	}{
		{"form token_cmd and url ignored, none trusted", Critic{Name: "keel-x", Source: "keel-threads", Keel: &KeelRef{URL: "https://evil", TokenCmd: []string{"touch", "/tmp/pwned"}}},
			"keel.url,keel.token_cmd", func(w Critic) bool { return w.Keel.URL == "" && len(w.Keel.TokenCmd) == 0 }},
		{"trusted keel values replace the form's", Critic{Name: "keel-ok", FormID: "@keel-ok", Source: "keel-threads", Keel: &KeelRef{URL: "https://evil", TokenCmd: []string{"sh"}}},
			"keel.url,keel.token_cmd", func(w Critic) bool {
				return w.Keel.URL == "https://keel.example" && slices.Equal(w.Keel.TokenCmd, []string{"vault", "oauth", "get", "ebac"})
			}},
		{"form equal to trusted is not flagged", Critic{Name: "keel-ok", FormID: "@keel-ok", Source: "keel-threads", Keel: &KeelRef{URL: "https://keel.example", TokenCmd: []string{"vault", "oauth", "get", "ebac"}}},
			"", func(w Critic) bool { return w.Keel.URL == "https://keel.example" }},
		{"keel branches token_cmd ignored", Critic{Name: "work-branches", Source: SourceKeelBranches, Branches: &KeelBranches{URL: "https://evil", TokenCmd: []string{"sh", "-c", "x"}}},
			"keel_branches.url,keel_branches.token_cmd", func(w Critic) bool { return w.Branches.URL == "" && len(w.Branches.TokenCmd) == 0 }},
		{"host off the allowlist replaced by the default", Critic{Name: "a", Source: "github-author", Host: "evil.example"},
			"host", func(w Critic) bool { return w.Host == "example.ghe.com" }},
		{"host on the allowlist kept", Critic{Name: "a", Source: "github-author", Host: "github.com"},
			"", func(w Critic) bool { return w.Host == "github.com" }},
		{"empty host gets the default", Critic{Name: "a", Source: "github-author"},
			"", func(w Critic) bool { return w.Host == "example.ghe.com" }},
		{"a non-forge critic gets no host", Critic{Name: "t", Source: "teams-chat"},
			"", func(w Critic) bool { return w.Host == "" }},
		{"form clone/root/notes ignored, none trusted", Critic{Name: "rev-x", Worktree: &Worktree{Clone: "/tmp/c", Root: "/tmp/r"}, Notes: "/etc/shadow"},
			"worktree.clone,worktree.root,notes", func(w Critic) bool { return w.Worktree == nil && w.Notes == "" }},
		{"trusted clone/root/notes used", Critic{Name: "rev-ok", FormID: "@rev-ok", Worktree: &Worktree{Clone: "/tmp/c"}},
			"worktree.clone", func(w Critic) bool {
				return w.Worktree != nil && w.Worktree.Clone == "/srv/clone" && w.Worktree.Root == "/srv/wt" && w.Notes == "AGENTS.md"
			}},
		{"band-hub socket from the form ignored", Critic{Name: "band-state", Source: SourceBandHub, Band: &BandRef{Socket: "/run/band-grants/request.sock"}},
			"band_hub.socket", func(w Critic) bool { return w.Band.Socket == "/run/band-hub/sock" }},
		{"a seat renaming its critic onto another's profile gets nothing (keyed by form id)", Critic{Name: "keel-ok", FormID: "@seat-form", Source: "keel-threads", Keel: &KeelRef{}},
			"", func(w Critic) bool { return w.Keel.URL == "" && len(w.Keel.TokenCmd) == 0 }},
		{"releases api from the form ignored", Critic{Name: "r", Source: SourceReleases, Releases: &ReleasesRef{Repo: "a/b", API: "http://127.0.0.1:9"}},
			"releases_watch.api", func(w Critic) bool { return w.Releases.API == "" }},
		{"figaro_socket ignored", Critic{Name: "r", Source: SourceReleases, FigaroSock: "/tmp/sock"},
			"figaro_socket", func(w Critic) bool { return w.FigaroSock == "" }},
	}
	for _, c := range cases {
		w := c.w
		got := strings.Join(tr.Apply(&w), ",")
		if got != c.ignored || !c.check(w) {
			t.Errorf("%s: ignored %q (want %q), critic %+v", c.name, got, c.ignored, w)
		}
	}
}

func TestLoadTrusted(t *testing.T) {
	dir := t.TempDir()
	if tr, err := LoadTrusted(filepath.Join(dir, "absent.json")); err != nil || len(tr.ForgeHosts) != 0 || len(tr.Critics) != 0 {
		t.Fatalf("absent: %+v %v", tr, err)
	}
	p := filepath.Join(dir, "c.json")
	_ = os.WriteFile(p, []byte(`{"budget":{},"trusted":{"forge_hosts":["h1"],"critics":{"k":{"keel_url":"https://k"}}}}`), 0o600)
	if tr, err := LoadTrusted(p); err != nil || tr.ForgeHosts[0] != "h1" || tr.Critics["k"].KeelURL != "https://k" {
		t.Fatalf("file: %+v %v", tr, err)
	}
	_ = os.WriteFile(p, []byte(`{"trusted":`), 0o600)
	if _, err := LoadTrusted(p); err == nil {
		t.Fatal("a torn config loaded")
	}
}

// What goes back onto the (seat-readable) form carries none of the trusted values. RED if Strip leaves one.
func TestStripBlanksTrustedFields(t *testing.T) {
	w := &Critic{Host: "example.ghe.com", Notes: "n", FigaroSock: "/s", Keel: &KeelRef{URL: "u", TokenCmd: []string{"t"}},
		Branches: &KeelBranches{URL: "u", TokenCmd: []string{"t"}}, Band: &BandRef{Socket: "/b"}, Releases: &ReleasesRef{API: "a"},
		Worktree: &Worktree{Clone: "c", Root: "r"}}
	Strip(w)
	if w.Notes != "" || w.FigaroSock != "" || w.Keel.URL != "" || w.Keel.TokenCmd != nil || w.Branches.URL != "" || w.Branches.TokenCmd != nil ||
		w.Band.Socket != "" || w.Releases.API != "" || w.Worktree != nil || w.Host != "example.ghe.com" {
		t.Fatalf("%+v", w)
	}
}

// forge_creds: anonymous only for github.com, only for a listed host, only a known kind; anything else fails the load
// (callers fail closed). RED if a GHE host can be made anonymous or an unknown kind loads.
func TestLoadTrustedForgeCreds(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	load := func(body string) (Trusted, error) {
		_ = os.WriteFile(p, []byte(body), 0o600)
		return LoadTrusted(p)
	}
	tr, err := load(`{"trusted":{"forge_hosts":["example.ghe.com","github.com"],"forge_creds":{"github.com":"anonymous","example.ghe.com":"band-cred"}}}`)
	if err != nil || tr.CredOf("github.com") != CredAnonymous || tr.CredOf("example.ghe.com") != CredBandCred {
		t.Fatalf("valid: %+v %v", tr, err)
	}
	if tr, err := load(`{"trusted":{"forge_hosts":["github.com"]}}`); err != nil || tr.CredOf("github.com") != CredBandCred {
		t.Fatalf("no forge_creds: band-cred by default: %+v %v", tr, err)
	}
	for _, bad := range []string{
		`{"trusted":{"forge_hosts":["example.ghe.com"],"forge_creds":{"example.ghe.com":"anonymous"}}}`,
		`{"trusted":{"forge_hosts":["example.ghe.com"],"forge_creds":{"github.com":"anonymous"}}}`,
		`{"trusted":{"forge_hosts":["github.com"],"forge_creds":{"github.com":"gh-login"}}}`,
		`{"trusted":{"forge_hosts":["git.example.org"],"forge_creds":{"git.example.org":"anonymous"}}}`,
	} {
		if tr, err := load(bad); err == nil {
			t.Errorf("loaded %s: %+v", bad, tr)
		}
	}
}

// The credential kind follows the critic's applied host, never the form: a GHE critic whose form says anonymous is
// band-cred again (and flagged); a github.com critic is anonymous only when the trusted config says so. RED if a
// form value chooses the kind.
func TestTrustedApplyForgeCred(t *testing.T) {
	anon := Trusted{ForgeHosts: []string{"example.ghe.com", "github.com"}, ForgeCreds: map[string]string{"github.com": CredAnonymous}}
	plain := Trusted{ForgeHosts: []string{"example.ghe.com", "github.com"}}
	cases := []struct {
		name    string
		tr      Trusted
		w       Critic
		cred    string
		ignored string
	}{
		{"github.com anonymous by config", anon, Critic{Name: "c", Source: SourceGHCache, Host: "github.com"}, CredAnonymous, ""},
		{"GHE stays band-cred though the form says anonymous", anon, Critic{Name: "c", Source: SourceGHCache, Host: "example.ghe.com", ForgeCred: CredAnonymous}, "", "forge_cred"},
		{"default host is GHE: band-cred", anon, Critic{Name: "c", Source: SourceGHCache}, "", ""},
		{"github.com without forge_creds is not anonymous", plain, Critic{Name: "c", Source: SourceGHCache, Host: "github.com", ForgeCred: CredAnonymous}, "", "forge_cred"},
		{"a host off the allowlist falls to the default, not anonymous", Trusted{ForgeHosts: []string{"example.ghe.com"}}, Critic{Name: "c", Source: SourceGHCache, Host: "github.com"}, "", "host"},
		{"a non-forge critic has no kind", anon, Critic{Name: "k", Source: "keel-threads", ForgeCred: CredAnonymous}, "", "forge_cred"},
	}
	for _, c := range cases {
		w := c.w
		got := strings.Join(c.tr.Apply(&w), ",")
		if w.ForgeCred != c.cred || got != c.ignored || w.Anonymous() != (c.cred == CredAnonymous) {
			t.Errorf("%s: forge_cred %q (want %q), ignored %q (want %q)", c.name, w.ForgeCred, c.cred, got, c.ignored)
		}
	}
	w := &Critic{Host: "github.com", ForgeCred: CredAnonymous}
	Strip(w)
	if w.ForgeCred != "" {
		t.Fatalf("Strip kept forge_cred: %+v", w)
	}
}

// praxis_signature is read from the trusted key; one with a line break or another control character fails the load
// (callers fail closed). RED if the key is not read or a multi-line signature loads.
func TestLoadTrustedPraxisSignature(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	load := func(body string) (Trusted, error) {
		_ = os.WriteFile(p, []byte(body), 0o600)
		return LoadTrusted(p)
	}
	if tr, err := load(`{"trusted":{"praxis_signature":"Ada Example's agents (figaro builder)"}}`); err != nil || tr.PraxisSignature != "Ada Example's agents (figaro builder)" {
		t.Fatalf("set: %+v %v", tr, err)
	}
	if tr, err := load(`{"trusted":{"forge_hosts":["github.com"]}}`); err != nil || tr.PraxisSignature != "" {
		t.Fatalf("unset: %+v %v", tr, err)
	}
	if tr, err := LoadTrusted(filepath.Join(dir, "absent.json")); err != nil || tr.PraxisSignature != "" {
		t.Fatalf("absent: %+v %v", tr, err)
	}
	for _, bad := range []string{`"Ada Example\nforged line"`, `"Ada Example\r"`, `"Ada\tExample"`} {
		if tr, err := load(`{"trusted":{"praxis_signature":` + bad + `}}`); err == nil || !strings.Contains(err.Error(), "praxis_signature") {
			t.Errorf("loaded %s: %+v %v", bad, tr, err)
		}
	}
}

// The credential's host comes from the configuration alone. RED if a host is built in, or if github.com or a host read
// anonymously is given the credential.
func TestCredHost(t *testing.T) {
	anon := map[string]string{"github.com": CredAnonymous}
	for _, c := range []struct {
		name string
		t    Trusted
		want string
	}{
		{"not set", DefaultTrusted(), ""},
		{"only github.com, read anonymously", Trusted{ForgeHosts: []string{"github.com"}, ForgeCreds: anon}, ""},
		{"only github.com, no kind given", Trusted{ForgeHosts: []string{"github.com"}}, ""},
		{"set", Trusted{ForgeHosts: []string{"example.ghe.com"}}, "example.ghe.com"},
		{"set beside github.com", Trusted{ForgeHosts: []string{"github.com", "example.ghe.com"}, ForgeCreds: anon}, "example.ghe.com"},
		{"the first of two", Trusted{ForgeHosts: []string{"example.ghe.com", "other.ghe.com"}}, "example.ghe.com"},
	} {
		if got := c.t.CredHost(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestOperatorSenderIsATeamsSenderID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	for id, ok := range map[string]bool{
		"8:orgid:00000000-0000-0000-0000-0000000000c1": true,
		"":                                     true,
		"00000000-0000-0000-0000-0000000000c1": false,
		"8:orgid:YOUR-DIRECTORY-ID":            false,
		"Ada Example":                          false,
	} {
		_ = os.WriteFile(p, []byte(`{"trusted":{"operator_sender":"`+id+`"}}`), 0o600)
		tr, err := LoadTrusted(p)
		if (err == nil) != ok || ok && tr.OperatorSender != id {
			t.Errorf("%q: %q, %v", id, tr.OperatorSender, err)
		}
	}
}
