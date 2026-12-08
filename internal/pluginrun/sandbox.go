package pluginrun

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jack-work/ebac/sdk/model"
)

// BwrapPath is bubblewrap's absolute path, fixed at build time:
//
//	-ldflags "-X github.com/jack-work/ebac/internal/pluginrun.BwrapPath=<store>/bin/bwrap"
//
// It is never looked up on PATH: whoever controls PATH would choose the
// sandbox.
var BwrapPath = ""

// SandboxOffEnv, set to "off", runs plugins unsandboxed. It exists for
// development builds without bubblewrap; a deployed unit never sets it.
const SandboxOffEnv = "EBAC_PLUGIN_SANDBOX"

// Grant is one of the core uid's access grants a plugin might use: a socket
// (or directory) that uid may reach and nothing else on the box can stand in
// for. Everything else a plugin could read is already bounded by Unix
// permissions and the unit's own hardening; these are the powers.
type Grant string

const (
	// GrantFigaro is the angelus socket. No plugin ever sees it.
	GrantFigaro Grant = "figaro"
	// GrantBandCred is band-cred's principal socket: GHE and Teams tokens.
	GrantBandCred Grant = "band-cred"
	// GrantCredCache is the runtime-dir cache of minted tokens.
	GrantCredCache Grant = "cred-cache"
	// GrantKeelEndpoint is the keel endpoint: read-only keel threads.
	GrantKeelEndpoint Grant = "keel-endpoint"
	// GrantBandGrants is band-grants' request socket: the uid files
	// requests as its principal (org-approve's tap requests).
	GrantBandGrants Grant = "band-grants"
	// GrantBandHub is the band hub's metadata reader socket.
	GrantBandHub Grant = "band-hub"
	// GrantStampKey is the HMAC key that stamps reviews and verdicts. No
	// plugin ever sees it: the core verifies and tells the plugin.
	GrantStampKey Grant = "stamp-key"
	// GrantGHESocket is ebac's GHE relay adapter socket (#80): every GHE byte
	// leaves through it under ebac's relay identity.
	GrantGHESocket Grant = "ghe-socket"
	// GrantRelayKey is ebac's relay caller key (#80). No plugin ever sees it:
	// only the adapter, a separate unit, reads it.
	GrantRelayKey Grant = "relay-key"
	// GrantRosterEndpoint is ebacd's roster endpoint (#102): the whole fleet's
	// roster. No plugin ever sees it (a plugin runs as ebac's uid, and a
	// read-only bind does not stop connect(2) on a socket).
	GrantRosterEndpoint Grant = "roster-endpoint"
	GrantGHConfig       Grant = "gh-config"
)

var GHTokenEnv = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}

func GHConfigDir() string {
	if d := os.Getenv("GH_CONFIG_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "gh")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "gh")
}

func holdsGHLogin(plugin string, c *model.Critic) bool {
	return slices.Contains(Needs(plugin, c), GrantGHConfig)
}

// Needs is what one plugin may use for one critic. The network is shared by
// every plugin (each reaches its upstream through the host's egress rules).
func Needs(plugin string, c *model.Critic) []Grant {
	g := needs(plugin, c)
	// #80: a plugin that holds GHE (band-cred) reaches GHE only through ebac's
	// GHE relay adapter socket; one without it does not see the socket.
	if slices.Contains(g, GrantBandCred) {
		g = append(g, GrantGHESocket, GrantGHConfig)
	}
	return g
}

func needs(plugin string, c *model.Critic) []Grant {
	if c != nil && c.Anonymous() {
		return nil
	}
	if c != nil && c.SourceName() == model.SourceReleases {
		return nil // public github.com releases, read without a credential
	}
	if c != nil && c.SourceName() == model.SourceGoalBeat {
		// #137: its whole input (the goal list, the listed PRs' cache gh)
		// arrives on stdin; it holds no forge credential: no grant at all.
		return nil
	}
	if c != nil && c.SourceName() == model.SourceOrgApprove {
		// GHE (reads, and the APPROVE after a /grants/ tap), and band-grants'
		// request socket: it files one request per candidate.
		return []Grant{GrantBandCred, GrantCredCache, GrantBandGrants}
	}
	if c != nil && c.SourceName() == model.SourceScout {
		// GHE, and the hub's metadata for the band jobs on each PR head.
		return []Grant{GrantBandCred, GrantCredCache, GrantBandHub}
	}
	switch plugin {
	case "gh", "tomb", "teamslive":
		return []Grant{GrantBandCred, GrantCredCache}
	case "approve":
		// GHE (ghe-ebac) and Teams (teams-ebac), both from band-cred; the
		// grants file it reads is world-readable band-grants state.
		return []Grant{GrantBandCred, GrantCredCache}
	case "keel":
		return []Grant{GrantKeelEndpoint}
	case "bandhub":
		// The hub, and GHE for the superseded check's branch tips.
		return []Grant{GrantBandHub, GrantBandCred, GrantCredCache}
	case "roster":
		// Its whole input arrives on stdin (plugin.Request.Arias): no grant at all.
		return nil
	}
	return nil
}

// Grants maps each grant to the paths that carry it on this box. A path is
// a socket (its directory is hidden) or a directory (hidden itself).
type Grants map[Grant][]string

// Sandbox runs each plugin under bubblewrap in its own user, pid and mount
// namespaces. The plugin sees the host filesystem except the grants it does
// not need: each of those is an empty tmpfs in its mount namespace, so for
// it the socket does not exist. The figaro grant is always hidden. It keeps
// no capabilities (bwrap drops them), so it cannot unmount a tmpfs; it may
// not create a nested user namespace (--disable-userns), so it cannot win
// them back; its own /proc (--unshare-pid) hides /proc/<core pid>/root, the
// other way to a hidden socket.
type Sandbox struct {
	Bwrap  string
	Grants Grants
	// Runtime are the core uid's runtime dirs (RuntimeDirs): each is an
	// empty tmpfs in every plugin's sandbox but for the needed grant paths
	// inside it (Keep), bound back.
	Runtime []string
	// Home is the core uid's home: read-only in every plugin's sandbox but
	// for the HomeWritable dirs (#86 r3).
	Home string
	// Drvfs are the WSL drvfs mounts (the Windows filesystem): masked.
	Drvfs []string
	// Profile is the core uid's nix profile dir
	// (/nix/var/nix/profiles/per-user/<name>): read-only.
	Profile string
}

// RuntimeDirs are this uid's runtime dirs: /run/user/<uid>, and
// $XDG_RUNTIME_DIR when it differs. Everything there but a needed grant is a
// endpoint a plugin must not reach (#86): the user bus and the systemd user
// manager (systemd-run --user starts a unit OUTSIDE the sandbox, where every
// hidden grant is in reach: measured 11-29, systemd-run --user --wait true
// exited 0 from inside), dbus-1, the vault agent, gcr's ssh agent.
func RuntimeDirs() []string {
	dirs := []string{filepath.Join("/run/user", strconv.Itoa(os.Getuid()))}
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" && filepath.Clean(rt) != dirs[0] {
		dirs = append(dirs, filepath.Clean(rt))
	}
	return dirs
}

// HomeWritable are the only dirs under the core uid's home a plugin may write
// (#86 r3, review B2: a read-only list of executed paths lost to a rename of
// their parent, and missed ~/.nix-profile; so the whole home is read-only and
// these are bound back): tomb's database and archive (the tomb and teamslive
// plugins; review r3 N1: no dir home-manager manages, where a planted file
// would fail its activation). One that does not exist stays
// absent (the home is read-only: it cannot be created either).
var HomeWritable = []string{".config/tomb", ".local/share/tomb"}

// ProfilesRoot holds each user's nix profiles: /etc/profiles/per-user/<name>
// and the ebac CLI's sudo endpoint resolve through <root>/<name> (review r2 B1).
var ProfilesRoot = "/nix/var/nix/profiles/per-user"

// WSLEndpoints run Windows binaries OUTSIDE the sandbox through WSL interop
// (binfmt + the /run/WSL interop sockets; review r2 B3), and WSLg's sockets.
var WSLEndpoints = []string{"/run/WSL", "/mnt/wslg"}

// DrvfsMounts are the mount points of WSL drvfs (fstype 9p with
// aname=drvfs, or drvfs) in a /proc/<pid>/mountinfo text: the Windows
// filesystem, mode 777, where a file a plugin writes (a Startup entry, a
// pwsh profile, .wslconfig) runs outside Linux (review r3 B1).
func DrvfsMounts(mountinfo string) []string {
	var out []string
	for _, line := range strings.Split(mountinfo, "\n") {
		pre, post, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		f, g := strings.Fields(pre), strings.Fields(post)
		if len(f) < 5 || len(g) < 3 {
			continue
		}
		if g[0] == "drvfs" || (g[0] == "9p" && strings.Contains(","+g[2], ",aname=drvfs")) {
			out = append(out, unescapeMount(f[4]))
		}
	}
	sort.Strings(out)
	return out
}

// unescapeMount undoes mountinfo's octal escapes (\040 is a space).
func unescapeMount(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// SessionEnv are the variables that name the session bus: never passed to a
// plugin.
var SessionEnv = []string{"DBUS_SESSION_BUS_ADDRESS", "WSL_INTEROP"}

// Keep is the needed grant paths of plugin for critic c (bound back inside a
// masked runtime dir).
func (s *Sandbox) Keep(plugin string, c *model.Critic) []string {
	need := map[Grant]bool{}
	for _, g := range Needs(plugin, c) {
		need[g] = true
	}
	var keep []string
	for g, paths := range s.Grants {
		if need[g] && g != GrantFigaro {
			keep = append(keep, paths...)
		}
	}
	if plugin == "bandhub" && c != nil && c.Band != nil && c.Band.Socket != "" {
		keep = append(keep, c.Band.Socket)
	}
	sort.Strings(keep)
	return keep
}

// Hide is the directories hidden from plugin for critic c: every grant it
// does not need, except a directory that also holds one it does.
func (s *Sandbox) Hide(plugin string, c *model.Critic) []string {
	need := map[Grant]bool{}
	for _, g := range Needs(plugin, c) {
		need[g] = true
	}
	needed := []string{}
	for g, paths := range s.Grants {
		if need[g] && g != GrantFigaro {
			needed = append(needed, paths...)
		}
	}
	if plugin == "bandhub" && c != nil && c.Band != nil && c.Band.Socket != "" {
		needed = append(needed, c.Band.Socket)
	}
	seen := map[string]bool{}
	var hide []string
	for g, paths := range s.Grants {
		if need[g] && g != GrantFigaro {
			continue
		}
		for _, p := range paths {
			d := hideDir(p)
			// Figaro is hidden even over a needed path (a misconfiguration
			// that then fails loudly); any other grant yields to a needed one.
			if d == "" || seen[d] || (g != GrantFigaro && holdsAny(d, needed)) {
				continue
			}
			seen[d] = true
			hide = append(hide, d)
		}
	}
	sort.Strings(hide)
	return hide
}

// hideDir is the directory to cover for a grant path: the path itself if it
// is a directory, else its parent; "" if it does not exist (nothing to hide)
// or is a filesystem root.
func hideDir(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return ""
	}
	d := p
	if !fi.IsDir() {
		d = filepath.Dir(p)
	}
	if d == "/" || d == "." {
		return ""
	}
	return d
}

func holdsAny(dir string, paths []string) bool {
	for _, p := range paths {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	return false
}

// Args is bwrap's argument list for one plugin executable: hide are the
// unneeded grant dirs (Hide), keep the needed grant paths (Keep).
func (s *Sandbox) Args(exe string, hide, keep []string) []string {
	args := []string{
		"--dev-bind", "/", "/",
		"--unshare-user", "--disable-userns",
		"--unshare-pid", "--proc", "/proc",
		"--die-with-parent",
	}
	// The home first: read-only, its writable dirs bound back. Every mount
	// below lands on top of it (a later read-only bind of the home would
	// bring back what a hide covered).
	if s.Home != "" {
		if fi, err := os.Stat(s.Home); err == nil && fi.IsDir() {
			args = append(args, "--ro-bind", s.Home, s.Home)
			for _, rel := range HomeWritable {
				p := filepath.Join(s.Home, rel)
				if fi, err := os.Stat(p); err == nil && fi.IsDir() {
					args = append(args, "--bind", p, p)
				}
			}
		}
	}
	if s.Profile != "" {
		if _, err := os.Stat(s.Profile); err == nil {
			args = append(args, "--ro-bind", s.Profile, s.Profile)
		}
	}
	for _, d := range hide {
		args = append(args, "--tmpfs", d)
	}
	// The runtime dirs: an empty tmpfs each, the needed grants inside bound
	// back (one that does not exist now has nothing to reach).
	for _, rt := range s.Runtime {
		if fi, err := os.Stat(rt); err != nil || !fi.IsDir() {
			continue
		}
		args = append(args, "--tmpfs", rt)
		for _, p := range keep {
			if strings.HasPrefix(p, rt+"/") {
				if _, err := os.Lstat(p); err == nil {
					args = append(args, "--bind", p, p)
				}
			}
		}
	}
	for _, d := range s.Drvfs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			args = append(args, "--tmpfs", d)
		}
	}
	for _, d := range WSLEndpoints {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			args = append(args, "--tmpfs", d)
		}
	}
	for _, v := range SessionEnv {
		args = append(args, "--unsetenv", v)
	}
	return append(args, "--", exe)
}

// NewSandbox is the sandbox this build runs plugins in. It fails closed: a
// build without BwrapPath refuses to run plugins unless SandboxOffEnv=off.
func NewSandbox(grants Grants) (*Sandbox, error) {
	if os.Getenv(SandboxOffEnv) == "off" {
		return nil, nil
	}
	if BwrapPath == "" {
		return nil, fmt.Errorf("this ebac was built without bubblewrap (pluginrun.BwrapPath): refusing to run plugins unsandboxed; set %s=off to allow it", SandboxOffEnv)
	}
	if len(grants[GrantFigaro]) == 0 {
		return nil, fmt.Errorf("sandbox: no figaro socket to hide")
	}
	home, _ := os.UserHomeDir()
	profile := ""
	if u, err := user.Current(); err == nil && u.Username != "" {
		profile = filepath.Join(ProfilesRoot, u.Username)
	}
	mi, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, fmt.Errorf("sandbox: reading the mount table for drvfs mounts: %w", err)
	}
	return &Sandbox{Bwrap: BwrapPath, Grants: grants, Runtime: RuntimeDirs(), Home: home, Profile: profile, Drvfs: DrvfsMounts(string(mi))}, nil
}
