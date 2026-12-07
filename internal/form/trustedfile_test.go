package form

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// Root's trusted config wins whenever it exists (even torn: it then fails closed, the user's file unread); without
// it, the user's $XDG_CONFIG_HOME/ebac/config.json is read; with neither, the defaults. A trusted file or its
// directory that another uid owns or group or others may write is refused (the defaults). RED if a user file
// outranks root's, or a writable one is read.
func TestTrustedFileRootElseUser(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "etc", "config.json")
	xdg := filepath.Join(dir, "xdg")
	user := filepath.Join(xdg, "ebac", "config.json")
	for _, d := range []string{filepath.Dir(root), filepath.Dir(user)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldRoot := rootTrustedPath
	rootTrustedPath = root
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Cleanup(func() { rootTrustedPath = oldRoot; ResetTrusted(model.TrustedConfigPath) })

	const userBody = `{"trusted":{"forge_hosts":["github.com"],"forge_creds":{"github.com":"anonymous"},` +
		`"critics":{"@c0ffee":{"authority":{"source":"github-cache","mode":"review"}}}},"registrations":{"gh-cache":{"form":"@c0ffee","critic":{}}}}`
	write := func(p, body string, mode os.FileMode) {
		t.Helper()
		_ = os.Chmod(p, 0o600)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	type want struct {
		path     string
		anon     bool
		critics  int
		declared bool
	}
	check := func(name string, w want) {
		t.Helper()
		PreferRootElseUserTrusted()
		tr := TrustedConfig()
		_, declared := Registrations()
		if TrustedPath != w.path || (tr.CredOf("github.com") == model.CredAnonymous) != w.anon || len(tr.Critics) != w.critics || declared != w.declared {
			t.Errorf("%s: path %s (want %s), anonymous %v, critics %d, declared %v; want %+v", name, TrustedPath, w.path,
				tr.CredOf("github.com") == model.CredAnonymous, len(tr.Critics), declared, w)
		}
	}

	check("neither", want{path: root})
	write(user, userBody, 0o600)
	check("user only", want{path: user, anon: true, critics: 1, declared: true})
	write(root, `{"trusted":{"forge_hosts":["microsoft.ghe.com"]}}`, 0o444)
	check("root wins", want{path: root})
	write(root, `{"trusted":`, 0o444)
	check("a torn root file still wins, closed", want{path: root})
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	write(user, userBody, 0o664)
	check("a group-writable user file is refused", want{path: user})
	write(user, userBody, 0o600)
	if err := os.Chmod(filepath.Dir(user), 0o777); err != nil {
		t.Fatal(err)
	}
	check("a world-writable user dir is refused", want{path: user})
	if err := os.Chmod(filepath.Dir(user), 0o700); err != nil {
		t.Fatal(err)
	}
	check("restored", want{path: user, anon: true, critics: 1, declared: true})
}
