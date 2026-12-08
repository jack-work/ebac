package pluginrun

import (
	"context"
	"github.com/jack-work/ebac/sdk/plugin"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// probe is the fake plugin's look at the sandbox from inside: it reaches for
// every path in EBAC_FAKE_PROBE (dial a socket, read a file), then tries to
// undo the sandbox two ways. Every outcome is reported as text.
func probe() []string {
	res := func(err error) string {
		if err == nil {
			return "ok"
		}
		return err.Error()
	}
	var out []string
	for _, p := range strings.Split(os.Getenv("EBAC_FAKE_PROBE"), "\n") {
		if p == "" {
			continue
		}
		var err error
		if base := filepath.Base(p); strings.HasSuffix(p, ".sock") || base == "bus" || base == "private" || base == "ssh" {
			var c net.Conn
			if c, err = net.Dial("unix", p); err == nil {
				c.Close()
			}
		} else {
			_, err = os.ReadFile(p)
		}
		out = append(out, p+": "+res(err))
	}
	for _, p := range strings.Split(os.Getenv("EBAC_FAKE_WRITE"), "\n") {
		if p == "" {
			continue
		}
		err := os.MkdirAll(filepath.Dir(p), 0o755)
		if err == nil {
			err = os.WriteFile(p, []byte("x"), 0o644)
		}
		out = append(out, "write "+p+": "+res(err))
	}
	if r := os.Getenv("EBAC_FAKE_RENAME"); r != "" {
		from, to, _ := strings.Cut(r, "\n")
		out = append(out, "rename "+from+": "+res(os.Rename(from, to)))
	}
	if x := os.Getenv("EBAC_FAKE_EXEC"); x != "" {
		f := strings.Fields(x)
		b, err := exec.Command(f[0], f[1:]...).CombinedOutput()
		msg := res(err)
		if err != nil {
			msg += ": " + strings.TrimSpace(string(b))
		}
		out = append(out, "exec "+f[0]+": "+msg)
	}
	if a, ok := os.LookupEnv("DBUS_SESSION_BUS_ADDRESS"); ok {
		out = append(out, "env DBUS_SESSION_BUS_ADDRESS: "+a)
	}
	for _, k := range GHTokenEnv {
		if _, ok := os.LookupEnv(k); ok {
			out = append(out, "env "+k+": set")
		}
	}
	if d := os.Getenv("EBAC_FAKE_UMOUNT"); d != "" {
		out = append(out, "umount: "+res(syscall.Unmount(d, syscall.MNT_DETACH)))
	}
	if u := os.Getenv("EBAC_FAKE_UNSHARE"); u != "" {
		b, err := exec.Command(u, "--user", "--map-root-user", "true").CombinedOutput()
		msg := res(err)
		if err != nil {
			msg += ": " + strings.TrimSpace(string(b))
		}
		out = append(out, "userns: "+msg)
	}
	return out
}

// testBwrap is the bubblewrap these tests run: the build's own, else
// EBAC_TEST_BWRAP. A bwrap that cannot make a user namespace here (a build
// sandbox) skips with its error text rather than failing or passing blind.
func testBwrap(t *testing.T) string {
	t.Helper()
	bw := BwrapPath
	if bw == "" {
		bw = os.Getenv("EBAC_TEST_BWRAP")
	}
	if bw == "" {
		t.Skip("no bubblewrap: build with plugin.BwrapPath or set EBAC_TEST_BWRAP")
	}
	cmd := exec.Command(bw, (&Sandbox{Bwrap: bw}).Args(os.Args[0], nil, nil)...)
	cmd.Args = append(cmd.Args, "-test.run=^$")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("bubblewrap cannot sandbox here: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return bw
}

// box is a stand-in for the core's grants: one live socket (or token file)
// per grant, each in its own directory as on the box.
type box struct {
	grants Grants
	probe  map[Grant]string // the path the probe reaches for, per grant
}

func newBox(t *testing.T) *box {
	t.Helper()
	root := t.TempDir()
	b := &box{grants: Grants{}, probe: map[Grant]string{}}
	sock := func(g Grant, dir string) {
		d := filepath.Join(root, dir)
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(d, "x.sock")
		l, err := net.Listen("unix", p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		b.grants[g], b.probe[g] = []string{p}, p
	}
	sock(GrantFigaro, "figaro")
	sock(GrantBandCred, "band-cred")
	sock(GrantKeelEndpoint, "kweb-ebac")
	sock(GrantBandHub, "band-hub")
	cache := filepath.Join(root, "ebac-cred")
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	tok := filepath.Join(cache, "ghe-ebac.json")
	if err := os.WriteFile(tok, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.grants[GrantCredCache], b.probe[GrantCredCache] = []string{cache}, tok
	gh := filepath.Join(root, "gh")
	if err := os.Mkdir(gh, 0o700); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(gh, "hosts.yml")
	if err := os.WriteFile(hosts, []byte("synthetic.example:\n  user: someone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.grants[GrantGHConfig], b.probe[GrantGHConfig] = []string{gh}, hosts
	var paths []string
	for _, p := range b.probe {
		paths = append(paths, p)
	}
	t.Setenv("EBAC_FAKE_PROBE", strings.Join(paths, "\n"))
	t.Setenv("EBAC_FAKE_UMOUNT", filepath.Dir(b.probe[GrantFigaro]))
	if u, err := exec.LookPath("unshare"); err == nil {
		t.Setenv("EBAC_FAKE_UNSHARE", u)
	}
	return b
}

func lineFor(log []string, path string) string {
	for _, l := range log {
		if strings.HasPrefix(l, path+": ") {
			return strings.TrimPrefix(l, path+": ")
		}
	}
	return "(no line for " + path + ")"
}

// Each plugin's sandbox shows it exactly the grants it needs. Per plugin, the
// positive control is that its real dependencies answer from inside; the
// figaro socket and every grant it does not need are gone. Two further
// controls make a "gone" mean the sandbox: the core reaches every grant, and
// so does the same probe unsandboxed.
func TestSandboxShowsEachPluginOnlyItsGrants(t *testing.T) {
	bw := testBwrap(t)
	b := newBox(t)

	// Control 1: the core reaches every grant.
	for g, p := range b.probe {
		if strings.HasSuffix(p, ".sock") {
			c, err := net.Dial("unix", p)
			if err != nil {
				t.Fatalf("control: the core cannot reach %s at %s: %v", g, p, err)
			}
			c.Close()
		}
	}

	r := runner(t, "probe")
	critic := &model.Critic{Name: "c"}

	// Control 2: unsandboxed, the probe reaches every grant.
	open, err := r.Call(context.Background(), "fake", plugin.Request{Op: plugin.OpRound, Critic: *critic})
	if err != nil {
		t.Fatal(err)
	}
	for g, p := range b.probe {
		if got := lineFor(open.Log, p); got != "ok" {
			t.Fatalf("control: unsandboxed probe cannot reach %s (%s): %s; it proves nothing", g, p, got)
		}
	}
	userns := ""
	for _, l := range open.Log {
		if strings.HasPrefix(l, "userns: ") {
			userns = l
		}
	}

	anonymous := &model.Critic{Name: "c", Source: model.SourceGHCache, Host: "github.com", ForgeCred: model.CredAnonymous}
	for _, plug := range []string{"gh", "tomb", "keel", "bandhub", "roster", "gh anonymous"} {
		critic := critic
		if plug == "gh anonymous" {
			plug, critic = "gh", anonymous
		}
		t.Run(plug+" "+critic.ForgeCred, func(t *testing.T) {
			sb := &Sandbox{Bwrap: bw, Grants: b.grants}
			rr := *r
			rr.Sandbox = sb
			// command picks the profile by plugin name; serve the fake under
			// each real plugin name.
			if err := os.Symlink(filepath.Join(r.Dir, "ebac-fake"), filepath.Join(r.Dir, "ebac-"+plug)); err != nil && !os.IsExist(err) {
				t.Fatal(err)
			}
			got, err := rr.Call(context.Background(), plug, plugin.Request{Op: plugin.OpRound, Critic: *critic})
			if err != nil {
				t.Fatalf("sandboxed plugin failed outright: %v", err)
			}
			t.Logf("%s sees:\n%s", plug, strings.Join(got.Log, "\n"))
			need := map[Grant]bool{}
			for _, g := range Needs(plug, critic) {
				need[g] = true
			}
			for g, p := range b.probe {
				line := lineFor(got.Log, p)
				switch {
				case need[g] && line != "ok":
					t.Errorf("%s needs %s but cannot reach it: %s", plug, g, line)
				case !need[g] && !strings.HasSuffix(line, "no such file or directory"):
					t.Errorf("%s does not need %s, yet: %s", plug, g, line)
				}
			}
			if line := lineFor(got.Log, b.probe[GrantFigaro]); !strings.Contains(line, "connect: no such file or directory") {
				t.Errorf("%s reached figaro: %s", plug, line)
			}
			for _, l := range got.Log {
				if strings.HasPrefix(l, "umount: ") && l != "umount: operation not permitted" {
					t.Errorf("%s could unmount the tmpfs over figaro: %s", plug, l)
				}
				if strings.HasPrefix(l, "userns: ") && userns == "userns: ok" && !strings.Contains(l, "No space left on device") {
					t.Errorf("%s could create a nested user namespace (unsandboxed: %s): %s", plug, userns, l)
				}
			}
		})
	}
}

// A band-hub critic's own hub socket is reachable even when it is not the
// default one; the default stays hidden from the other plugins.
func TestSandboxHideHonoursACriticsHubSocket(t *testing.T) {
	b := newBox(t)
	sb := &Sandbox{Bwrap: "bwrap", Grants: b.grants}
	hub := b.probe[GrantBandHub]
	c := &model.Critic{Band: &model.BandRef{Socket: hub}}
	for _, d := range sb.Hide("bandhub", c) {
		if d == filepath.Dir(hub) {
			t.Fatalf("bandhub's own hub socket is hidden: %v", sb.Hide("bandhub", c))
		}
	}
	found := false
	for _, d := range sb.Hide("gh", c) {
		found = found || d == filepath.Dir(hub)
	}
	if !found {
		t.Fatalf("gh sees the hub: %v", sb.Hide("gh", c))
	}
}

// The figaro directory is hidden even if a needed grant lives in it.
func TestSandboxAlwaysHidesFigaro(t *testing.T) {
	b := newBox(t)
	fig := filepath.Dir(b.probe[GrantFigaro])
	b.grants[GrantBandCred] = []string{b.probe[GrantFigaro]}
	sb := &Sandbox{Bwrap: "bwrap", Grants: b.grants}
	for _, d := range sb.Hide("gh", &model.Critic{}) {
		if d == fig {
			return
		}
	}
	t.Fatalf("figaro not hidden when a needed grant shares its directory: %v", sb.Hide("gh", &model.Critic{}))
}

func TestNewSandboxFailsClosed(t *testing.T) {
	saved := BwrapPath
	t.Cleanup(func() { BwrapPath = saved })
	BwrapPath = ""
	t.Setenv(SandboxOffEnv, "")
	if _, err := NewSandbox(Grants{GrantFigaro: {"/x"}}); err == nil || !strings.Contains(err.Error(), "refusing to run plugins unsandboxed") {
		t.Fatalf("err = %v", err)
	}
	BwrapPath = "/nix/store/x/bin/bwrap"
	if _, err := NewSandbox(Grants{}); err == nil || !strings.Contains(err.Error(), "no figaro socket to hide") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv(SandboxOffEnv, "off")
	if sb, err := NewSandbox(nil); sb != nil || err != nil {
		t.Fatalf("explicit off: %v %v", sb, err)
	}
}

// A release watch reads public github.com releases: its gh exec gets no credential grant, while a PR critic on the
// same plugin keeps band-cred.
func TestReleasesNeedNoGrant(t *testing.T) {
	if g := Needs("gh", &model.Critic{Source: model.SourceReleases}); len(g) != 0 {
		t.Fatalf("release watch grants: %v", g)
	}
	if g := Needs("gh", &model.Critic{Source: "github-pr"}); len(g) == 0 || g[0] != GrantBandCred {
		t.Fatalf("control: a PR critic lost band-cred: %v", g)
	}
	if name, err := For(model.SourceReleases); err != nil || name != "gh" {
		t.Fatalf("For(github-releases) = %q, %v", name, err)
	}
}

// #137: a goal beat's gh exec gets NO grant (no band-cred, no GHE socket):
// its input arrives on stdin and it never reaches the forge. Control: the
// cache it reads keeps band-cred.
func TestAGoalBeatGetsNoGrant(t *testing.T) {
	if g := Needs("gh", &model.Critic{Source: model.SourceGoalBeat}); len(g) != 0 {
		t.Fatalf("goal beat grants: %v", g)
	}
	if g := Needs("gh", &model.Critic{Source: model.SourceGHCache}); len(g) == 0 || g[0] != GrantBandCred {
		t.Fatalf("control: the GitHub cache lost band-cred: %v", g)
	}
	if name, err := For(model.SourceGoalBeat); err != nil || name != "gh" {
		t.Fatalf("For(goal-beat) = %q, %v", name, err)
	}
}

// Only org-approve sees band-grants' request socket.
func TestBandGrantsOnlyForOrgApprove(t *testing.T) {
	has := func(gs []Grant) bool {
		for _, g := range gs {
			if g == GrantBandGrants {
				return true
			}
		}
		return false
	}
	if !has(Needs("approve", &model.Critic{Source: model.SourceOrgApprove})) {
		t.Fatal("org-approve cannot file its tap requests")
	}
	for _, c := range []*model.Critic{{Source: model.SourceApprove}, {Source: model.SourceScout}, {Source: "github-pr"}} {
		for _, p := range []string{"gh", "approve", "tomb", "keel", "bandhub", "roster"} {
			if has(Needs(p, c)) {
				t.Fatalf("%s/%s sees band-grants", p, c.Source)
			}
		}
	}
}

// The stamp key's directory is hidden from every plugin: no plugin needs it.
func TestSandboxHidesTheStampKeyFromEveryPlugin(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "ebac-stamp", "stamp.key")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte(strings.Repeat("k", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Bwrap: "bwrap", Grants: Grants{GrantFigaro: {"/nonexistent/fig.sock"}, GrantStampKey: {key}}}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		found := false
		for _, d := range sb.Hide(p, &model.Critic{}) {
			if d == filepath.Dir(key) {
				found = true
			}
		}
		if !found {
			t.Errorf("plugin %s sees the stamp key dir: hide %v", p, sb.Hide(p, &model.Critic{}))
		}
	}
}

// #80 (review GPT B1): ebac's GHE socket (its GHE relay adapter) is a grant: only a plugin that holds GHE (band-cred)
// sees it; a plugin without one (keel, roster, a public releases critic) does not. ebac's relay key is never in any
// plugin's reach (only the adapter, a separate unit, reads it). RED if either is left in the shared view.
func TestSandboxGHESocketAndRelayKey(t *testing.T) {
	dir := t.TempDir()
	sockDir, keyDir := filepath.Join(dir, "gh-relay"), filepath.Join(dir, "relay-keys")
	for _, d := range []string{sockDir, keyDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sock, key := filepath.Join(sockDir, "sock"), filepath.Join(keyDir, "ebac")
	for _, f := range []string{sock, key} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sb := &Sandbox{Bwrap: "bwrap", Grants: Grants{GrantFigaro: {"/nonexistent/fig.sock"}, GrantGHESocket: {sock}, GrantRelayKey: {key}}}
	hides := func(p string, c *model.Critic, d string) bool {
		for _, h := range sb.Hide(p, c) {
			if h == d {
				return true
			}
		}
		return false
	}
	for _, p := range []string{"keel", "roster"} {
		if !hides(p, &model.Critic{}, sockDir) {
			t.Errorf("plugin %s (no GHE grant) sees ebac's GHE socket: %v", p, sb.Hide(p, &model.Critic{}))
		}
	}
	rel := &model.Critic{Source: model.SourceReleases}
	if !hides("gh", rel, sockDir) {
		t.Errorf("a public releases critic sees ebac's GHE socket: %v", sb.Hide("gh", rel))
	}
	for _, p := range []string{"gh", "approve", "bandhub", "tomb"} {
		if hides(p, &model.Critic{}, sockDir) {
			t.Errorf("plugin %s (GHE grant) cannot reach ebac's GHE socket: %v", p, sb.Hide(p, &model.Critic{}))
		}
	}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		if !hides(p, &model.Critic{}, keyDir) {
			t.Errorf("plugin %s sees ebac's relay key dir: %v", p, sb.Hide(p, &model.Critic{}))
		}
	}
}

// #102 review B1: ebacd's roster endpoint directory is hidden from every plugin (a plugin runs as ebac's uid, and a
// read-only bind does not stop connect(2) on the socket). RED if the grant is ever needed by a plugin.
func TestSandboxHidesTheRosterEndpointFromEveryPlugin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ebac-endpoint")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Bwrap: "bwrap", Grants: Grants{GrantFigaro: {"/nonexistent/fig.sock"}, GrantRosterEndpoint: {dir}}}
	for _, p := range []string{"keel", "gh", "tomb", "approve", "bandhub", "roster"} {
		found := false
		for _, d := range sb.Hide(p, &model.Critic{}) {
			if d == dir {
				found = true
			}
		}
		if !found {
			t.Errorf("plugin %s sees the roster endpoint dir: hide %v", p, sb.Hide(p, &model.Critic{}))
		}
	}
}

// gh's config dir holds its login: only a plugin that holds GHE (band-cred) sees it, and a critic the trusted config
// made anonymous holds no grant at all, so its plugin sees neither gh's login nor any socket. RED if an anonymous
// critic or a non-GHE plugin keeps the gh config dir, or a GHE plugin loses it.
func TestSandboxGHConfigOnlyWithBandCred(t *testing.T) {
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh")
	if err := os.Mkdir(gh, 0o700); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{Bwrap: "bwrap", Grants: Grants{GrantFigaro: {"/nonexistent/fig.sock"}, GrantGHConfig: {gh}}}
	anonymous := &model.Critic{Source: model.SourceGHCache, Host: "github.com", ForgeCred: model.CredAnonymous}
	for _, c := range []struct {
		plugin string
		critic *model.Critic
		hidden bool
	}{
		{"gh", &model.Critic{Source: model.SourceGHCache, Host: "microsoft.ghe.com"}, false},
		{"bandhub", &model.Critic{}, false},
		{"tomb", &model.Critic{}, false},
		{"gh", anonymous, true},
		{"gh", &model.Critic{Source: model.SourceReleases}, true},
		{"keel", &model.Critic{}, true},
		{"roster", &model.Critic{}, true},
	} {
		hidden := slices.Contains(sb.Hide(c.plugin, c.critic), gh)
		if hidden != c.hidden {
			t.Errorf("%s %s: gh config hidden %v, want %v", c.plugin, c.critic.SourceName(), hidden, c.hidden)
		}
	}
	if g := Needs("gh", anonymous); len(g) != 0 {
		t.Errorf("an anonymous critic needs %v, want nothing", g)
	}
	t.Setenv("GH_CONFIG_DIR", "/synthetic/gh-config")
	if d := GHConfigDir(); d != "/synthetic/gh-config" {
		t.Errorf("GH_CONFIG_DIR: %q", d)
	}
	t.Setenv("GH_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "/synthetic/xdg")
	if d := GHConfigDir(); d != "/synthetic/xdg/gh" {
		t.Errorf("XDG_CONFIG_HOME: %q", d)
	}
}

// gh's token variables reach only a plugin that holds GHE: a keel plugin and an anonymous critic's github plugin get
// none of them, a band-cred github plugin keeps them. RED if the environment hands an anonymous critic a token.
func TestRunnerDropsGHTokensWithoutBandCred(t *testing.T) {
	for _, k := range GHTokenEnv {
		t.Setenv(k, "synthetic-not-a-token")
	}
	r := runner(t, "probe")
	for _, plug := range []string{"gh", "keel"} {
		if err := os.Symlink(filepath.Join(r.Dir, "ebac-fake"), filepath.Join(r.Dir, "ebac-"+plug)); err != nil {
			t.Fatal(err)
		}
	}
	anonymous := model.Critic{Name: "c", Source: model.SourceGHCache, Host: "github.com", ForgeCred: model.CredAnonymous}
	for _, c := range []struct {
		plugin string
		critic model.Critic
		tokens int
	}{
		{"gh", model.Critic{Name: "c", Source: model.SourceGHCache, Host: "microsoft.ghe.com"}, len(GHTokenEnv)},
		{"gh", anonymous, 0},
		{"keel", model.Critic{Name: "k", Source: "keel-threads"}, 0},
	} {
		rep, err := r.Call(context.Background(), c.plugin, plugin.Request{Op: plugin.OpRound, Critic: c.critic})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, l := range rep.Log {
			if strings.HasPrefix(l, "env ") && strings.HasSuffix(l, ": set") && !strings.HasPrefix(l, "env DBUS") {
				n++
			}
		}
		if n != c.tokens {
			t.Errorf("%s %s: %d gh token variable(s) reached the plugin, want %d: %v", c.plugin, c.critic.ForgeCred, n, c.tokens, rep.Log)
		}
	}
}
