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
	// Session are the core uid's session-manager doors (SessionDoors):
	// masked in every plugin's sandbox whatever it needs.
	Session []string
}

// sessionDoorNames are the session-manager doors under a runtime dir: the user
// bus socket, the systemd user manager's directory (its private socket) and
// dbus-1. Through any of them a plugin could ask the core uid's systemd to
// start a unit OUTSIDE the sandbox (systemd-run --user), where every hidden
// grant is in reach (#86, measured 11-29: systemd-run --user --wait true
// exited 0 from inside the sandbox).
var sessionDoorNames = []string{"bus", "systemd", "dbus-1"}

// SessionDoors are the session-manager doors of this uid: under
// /run/user/<uid> and under $XDG_RUNTIME_DIR when it differs.
func SessionDoors() []string {
	dirs := []string{filepath.Join("/run/user", strconv.Itoa(os.Getuid()))}
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" && filepath.Clean(rt) != dirs[0] {
		dirs = append(dirs, filepath.Clean(rt))
	}
	var doors []string
	for _, d := range dirs {
		for _, n := range sessionDoorNames {
			doors = append(doors, filepath.Join(d, n))
		}
	}
	return doors
}

// SessionEnv are the variables that name the session bus: never passed to a
// plugin.
var SessionEnv = []string{"DBUS_SESSION_BUS_ADDRESS"}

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

// Args is bwrap's argument list for one plugin executable.
func (s *Sandbox) Args(exe string, hide []string) []string {
	args := []string{
		"--dev-bind", "/", "/",
		"--unshare-user", "--disable-userns",
		"--unshare-pid", "--proc", "/proc",
		"--die-with-parent",
	}
	for _, d := range hide {
		args = append(args, "--tmpfs", d)
	}
	// The session manager's doors, after the hides (a hidden runtime dir is
	// then masked inside the tmpfs, harmlessly): a directory becomes an
	// empty tmpfs, a socket /dev/null (connect: connection refused). One
	// that does not exist now has nothing to reach.
	for _, p := range s.Session {
		fi, err := os.Lstat(p)
		switch {
		case err != nil:
		case fi.IsDir():
			args = append(args, "--tmpfs", p)
		default:
			args = append(args, "--ro-bind", "/dev/null", p)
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
	return &Sandbox{Bwrap: BwrapPath, Grants: grants, Session: SessionDoors()}, nil
}
