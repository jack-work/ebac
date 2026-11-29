package pluginrun

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gluck/ebac/sdk/model"
)

// BwrapPath is bubblewrap's absolute path, fixed at build time:
//
//	-ldflags "-X github.com/gluck/ebac/internal/pluginrun.BwrapPath=<store>/bin/bwrap"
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
	// GrantKeelDoor is the keel door: read-only keel threads.
	GrantKeelDoor Grant = "keel-door"
	// GrantBandGrants is band-grants' request socket: the uid files
	// requests as its principal (org-approve's tap requests).
	GrantBandGrants Grant = "band-grants"
	// GrantBandHub is the band hub's metadata reader socket.
	GrantBandHub Grant = "band-hub"
	// GrantStampKey is the HMAC key that stamps reviews and verdicts. No
	// plugin ever sees it: the core verifies and tells the plugin.
	GrantStampKey Grant = "stamp-key"
)

// Needs is what one plugin may use for one critic. The network is shared by
// every plugin (each reaches its upstream through the host's egress rules).
func Needs(plugin string, c *model.Critic) []Grant {
	if c != nil && c.SourceName() == model.SourceReleases {
		return nil // public github.com releases, read without a credential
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
		return []Grant{GrantKeelDoor}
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
	// Home is the core uid's home: its HomeExec paths are read-only (or
	// masked when absent) in every plugin's sandbox.
	Home string
}

// RuntimeDirs are this uid's runtime dirs: /run/user/<uid>, and
// $XDG_RUNTIME_DIR when it differs. Everything there but a needed grant is a
// door a plugin must not reach (#86): the user bus and the systemd user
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

// HomeExec are the paths under the core uid's home that something running
// OUTSIDE the sandbox later executes or loads as that uid (#86 r2): the
// systemd user manager's units, drop-ins and environment (an ExecStartPre or
// an LD_PRELOAD there runs at the next reload), git's and ssh's config (hooks,
// fsmonitor, ProxyCommand), shell start files, nix and home-manager profiles
// and their PATH entries. A plugin sees each read-only; an absent directory is
// masked (a read-only empty directory), so it cannot create it either; an
// absent file stays absent (no unsandboxed ebac process sources one today).
// Kind: true for a directory.
var HomeExec = map[string]bool{
	".config/systemd": true, ".local/share/systemd": true, ".config/environment.d": true,
	".config/git": true, ".ssh": true, ".config/nix": true, ".config/nixpkgs": true,
	".config/home-manager": true, ".local/state/nix": true, ".local/state/home-manager": true,
	".local/bin": true, ".config/fish": true, ".config/autostart": true,
	".gitconfig": false, ".profile": false, ".bashrc": false, ".bash_profile": false,
	".bash_login": false, ".bash_logout": false, ".pam_environment": false,
	".zshrc": false, ".zshenv": false, ".zprofile": false,
}

// emptyDir is a read-only empty directory to mask an absent HomeExec dir.
var emptyDir = "/var/empty"

// SessionEnv are the variables that name the session bus: never passed to a
// plugin.
var SessionEnv = []string{"DBUS_SESSION_BUS_ADDRESS"}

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
	// The home's executed and loaded paths: read-only, or masked if absent.
	if s.Home != "" {
		rels := make([]string, 0, len(HomeExec))
		for rel := range HomeExec {
			rels = append(rels, rel)
		}
		sort.Strings(rels)
		for _, rel := range rels {
			p := filepath.Join(s.Home, rel)
			switch _, err := os.Lstat(p); {
			case err == nil:
				args = append(args, "--ro-bind", p, p)
			case HomeExec[rel]:
				// An absent dir is masked (bwrap makes an empty mount point:
				// harmless to the manager that would read it).
				args = append(args, "--ro-bind", emptyDir, p)
			}
			// An absent FILE is left absent: masking it would create an empty
			// file home-manager then refuses to clobber.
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
	return &Sandbox{Bwrap: BwrapPath, Grants: grants, Runtime: RuntimeDirs(), Home: home}, nil
}
