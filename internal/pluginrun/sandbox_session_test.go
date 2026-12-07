package pluginrun

import (
	"context"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// listen serves a unix socket at p until the test ends.
func listen(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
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
}

// #86: the core uid's session manager is an endpoint out of the sandbox. Through
// the user bus ($XDG_RUNTIME_DIR/bus) or systemd's private socket
// ($XDG_RUNTIME_DIR/systemd/private) a plugin could run `systemd-run --user`
// as the core uid OUTSIDE bubblewrap, where every hidden grant is in reach
// (measured 11-29 on the box: from inside today's sandbox args,
// `systemd-run --user --wait true` exits 0). Every plugin's sandbox must show
// neither endpoint, nor DBUS_SESSION_BUS_ADDRESS, nor the stamp key, while a
// needed grant in the same runtime dir (the cred cache) stays readable.
// Controls: unsandboxed, the same probe reaches every endpoint.
func TestSandboxHidesTheSessionManager(t *testing.T) {
	bw := testBwrap(t)
	saved := BwrapPath
	t.Cleanup(func() { BwrapPath = saved })
	BwrapPath = bw
	t.Setenv(SandboxOffEnv, "")

	rt := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", rt)
	bus := filepath.Join(rt, "bus")
	private := filepath.Join(rt, "systemd", "private")
	svc := filepath.Join(rt, "dbus-1", "services", "probe.service")
	listen(t, bus)
	listen(t, private)
	if err := os.MkdirAll(filepath.Dir(svc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svc, []byte("[D-BUS Service]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+bus)

	fig := filepath.Join(rt, "figaro", "angelus.sock")
	listen(t, fig)
	cache := filepath.Join(rt, "ebac-cred")
	tok := filepath.Join(cache, "ghe-ebac.json")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tok, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(t.TempDir(), "ebac-stamp", "stamp.key")
	if err := os.MkdirAll(filepath.Dir(stamp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stamp, []byte(strings.Repeat("k", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	vault := filepath.Join(rt, "vault", "agent.sock")
	gcr := filepath.Join(rt, "gcr", "ssh")
	listen(t, vault)
	listen(t, gcr)
	endpoints := []string{bus, private, svc, vault, gcr}

	// r2 (review B1): the home's executed or loaded paths. A plugin must not
	// write a user unit drop-in, an environment.d file or a git config that
	// something unsandboxed runs later; tomb's own data dir stays writable.
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".config", "systemd", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	denied := []string{
		filepath.Join(home, ".config", "systemd", "user", "ebacd.service.d", "x.conf"),
		filepath.Join(home, ".config", "environment.d", "x.conf"), // absent: must not be creatable either
		filepath.Join(home, ".gitconfig"),
	}
	// r3 (review B2): ~/.nix-profile (absent here) must not be creatable, and
	// renaming a PARENT of a read-only path must fail (ebac owns ~/.config).
	denied = append(denied, filepath.Join(home, ".nix-profile"))
	// r3 (review r2 B1): the nix profile /etc/profiles/per-user/<name>
	// resolves through must not be repointable.
	savedRoot := ProfilesRoot
	t.Cleanup(func() { ProfilesRoot = savedRoot })
	ProfilesRoot = t.TempDir()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ProfilesRoot, me.Username), 0o755); err != nil {
		t.Fatal(err)
	}
	profileLink := filepath.Join(ProfilesRoot, me.Username, "profile-probe")
	denied = append(denied, profileLink)
	allowed := filepath.Join(home, ".config", "tomb", "probe")
	t.Setenv("EBAC_FAKE_WRITE", strings.Join(append(append([]string{}, denied...), allowed), "\n"))
	renameFrom := filepath.Join(home, ".config")
	t.Setenv("EBAC_FAKE_RENAME", renameFrom+"\n"+filepath.Join(home, ".config-moved"))
	// r3 (review B3): on WSL, interop runs a Windows binary OUTSIDE the
	// sandbox; from inside it must fail. Off WSL the row is not run.
	// The binary is a copy OFF drvfs (interop runs any PE file by binfmt, so a
	// plugin could drop one in /tmp): masking /mnt/c alone must not pass.
	cmdExe := ""
	wsl := false
	if _, err := os.Stat("/run/WSL"); err == nil {
		if b, err := os.ReadFile("/mnt/c/Windows/System32/cmd.exe"); err == nil {
			cmdExe = filepath.Join(t.TempDir(), "cmd.exe")
			if err := os.WriteFile(cmdExe, b, 0o755); err != nil {
				t.Fatal(err)
			}
			wsl = true
			t.Setenv("EBAC_FAKE_EXEC", cmdExe+" /c exit 0")
		}
	}
	t.Logf("WSL interop row: %v", wsl)
	// r4 (review r3 B1): a drvfs mount (/mnt/c) is the Windows filesystem,
	// mode 777: a file a plugin writes there (Startup folder, pwsh profile,
	// .wslconfig) runs outside Linux. From inside, no drvfs write may land.
	winProbe := ""
	if fi, err := os.Stat("/mnt/c/Users/Public"); err == nil && fi.IsDir() {
		winProbe = filepath.Join("/mnt/c/Users/Public", "ebac-sandbox-probe-"+filepath.Base(home))
		denied = append(denied, winProbe)
		t.Setenv("EBAC_FAKE_WRITE", os.Getenv("EBAC_FAKE_WRITE")+"\n"+winProbe)
		t.Cleanup(func() { _ = os.Remove(winProbe) })
	}
	t.Logf("drvfs row: %q", winProbe)
	t.Setenv("EBAC_FAKE_PROBE", strings.Join(append(append([]string{}, endpoints...), tok, stamp), "\n"))

	sb, err := NewSandbox(Grants{GrantFigaro: {fig}, GrantCredCache: {cache}, GrantStampKey: {stamp}})
	if err != nil || sb == nil {
		t.Fatalf("NewSandbox: %v %v", sb, err)
	}
	r := runner(t, "probe")
	critic := plugin.Request{Op: plugin.OpRound, Critic: model.Critic{Name: "c"}}

	// Control: unsandboxed, the probe reaches every endpoint and sees the address.
	open, err := r.Call(context.Background(), "fake", critic)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(endpoints, tok, stamp) {
		if got := lineFor(open.Log, p); got != "ok" {
			t.Fatalf("control: unsandboxed probe cannot reach %s: %s; it proves nothing", p, got)
		}
	}
	for _, p := range append(append([]string{}, denied...), allowed) {
		if got := lineFor(open.Log, "write "+p); got != "ok" {
			t.Fatalf("control: unsandboxed probe cannot write %s: %s; it proves nothing", p, got)
		}
	}
	if got := lineFor(open.Log, "rename "+renameFrom); got != "ok" {
		t.Fatalf("control: unsandboxed probe cannot rename %s: %s", renameFrom, got)
	}
	if err := os.Rename(filepath.Join(home, ".config-moved"), renameFrom); err != nil {
		t.Fatal(err)
	}
	if got := lineFor(open.Log, "exec "+cmdExe); wsl && got != "ok" {
		t.Fatalf("control: unsandboxed probe cannot run %s: %s", cmdExe, got)
	}
	// Reset what the control wrote: the sandboxed runs must create or change it themselves.
	for _, p := range []string{denied[0], denied[1], denied[3], denied[4], allowed, winProbe} {
		_ = os.Remove(p)
	}
	_ = os.Remove(filepath.Dir(denied[0]))
	_ = os.Remove(filepath.Dir(denied[1]))

	for _, plug := range []string{"gh", "tomb", "keel", "bandhub", "roster", "approve"} {
		t.Run(plug, func(t *testing.T) {
			rr := *r
			rr.Sandbox = sb
			if err := os.Symlink(filepath.Join(r.Dir, "ebac-fake"), filepath.Join(r.Dir, "ebac-"+plug)); err != nil && !os.IsExist(err) {
				t.Fatal(err)
			}
			got, err := rr.Call(context.Background(), plug, critic)
			if err != nil {
				t.Fatalf("sandboxed plugin failed outright: %v", err)
			}
			t.Logf("%s sees:\n%s", plug, strings.Join(got.Log, "\n"))
			for _, p := range endpoints {
				if line := lineFor(got.Log, p); line == "ok" || strings.HasPrefix(line, "(no line") {
					t.Errorf("%s reaches the session manager at %s: %s", plug, p, line)
				}
			}
			for _, l := range got.Log {
				if strings.HasPrefix(l, "env DBUS_SESSION_BUS_ADDRESS: ") {
					t.Errorf("%s is told the session bus: %s", plug, l)
				}
			}
			for _, p := range denied {
				if p == winProbe {
					// A masked drvfs is an empty tmpfs: the write may land
					// THERE. What must not happen is the file on Windows.
					if _, err := os.Stat(p); err == nil {
						t.Errorf("%s wrote %s on the Windows filesystem (probe said %s)", plug, p, lineFor(got.Log, "write "+p))
						_ = os.Remove(p)
					}
					continue
				}
				if line := lineFor(got.Log, "write "+p); line == "ok" || strings.HasPrefix(line, "(no line") {
					t.Errorf("%s writes %s, which runs outside the sandbox later: %s", plug, p, line)
				}
			}
			if line := lineFor(got.Log, "rename "+renameFrom); line == "ok" {
				t.Errorf("%s renames %s, defeating every read-only path under it", plug, renameFrom)
				_ = os.Rename(filepath.Join(home, ".config-moved"), renameFrom)
			}
			if line := lineFor(got.Log, "exec "+cmdExe); wsl && (line == "ok" || strings.HasPrefix(line, "(no line")) {
				t.Errorf("%s runs a Windows binary through WSL interop: %s", plug, line)
			}
			if line := lineFor(got.Log, "write "+allowed); line != "ok" {
				t.Errorf("%s cannot write tomb's data dir %s: %s", plug, allowed, line)
			}
			if line := lineFor(got.Log, stamp); line == "ok" {
				t.Errorf("%s reads the stamp key", plug)
			}
			needCache := false
			for _, g := range Needs(plug, &critic.Critic) {
				needCache = needCache || g == GrantCredCache
			}
			if line := lineFor(got.Log, tok); needCache && line != "ok" {
				t.Errorf("%s needs the cred cache beside the masked endpoints but cannot read it: %s", plug, line)
			}
		})
	}
}

// The drvfs mounts come from the mount table: 9p with aname=drvfs (any drive
// letter, any mount point, octal escapes undone) or fstype drvfs; WSL's other
// 9p mounts (drivers) are not the Windows filesystem.
func TestDrvfsMounts(t *testing.T) {
	mi := `90 97 0:36 / /usr/lib/wsl/drivers ro,nosuid shared:28 - 9p drivers ro,aname=drivers;fmask=222,access=client
333 97 0:73 / /mnt/c rw,noatime shared:32 - 9p C:\134 rw,aname=drvfs;path=C:\;uid=1000,access=client
334 97 0:74 / /mnt/my\040d rw,noatime shared:33 - 9p D:\134 rw,aname=drvfs;path=D:\,access=client
335 97 0:75 / /win/e rw shared:34 - drvfs E: rw,metadata
36 97 0:31 / /tmp rw shared:5 - tmpfs tmpfs rw`
	got := strings.Join(DrvfsMounts(mi), "|")
	if want := "/mnt/c|/mnt/my d|/win/e"; got != want {
		t.Fatalf("DrvfsMounts = %q, want %q", got, want)
	}
}
