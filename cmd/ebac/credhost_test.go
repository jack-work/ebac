package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
)

func withCredHost(t *testing.T, host string) {
	t.Helper()
	old, help := forge.CredHost(), forge.CredHostHelp()
	forge.SetCredHost(host, "")
	t.Cleanup(func() { forge.SetCredHost(old, help) })
}

func useConfig(t *testing.T, path string) {
	t.Helper()
	form.ResetTrusted(path)
	t.Cleanup(func() { form.ResetTrusted(model.TrustedConfigPath) })
	configureCredHost()
}

// Without a config file the error is a whole file to paste: with the host filled in it configures that host AND the
// limits that applied while there was no file. RED if the file it prints leaves the account unmetered.
func TestNoConfigFilePrintsAWholeFileWithTheLimits(t *testing.T) {
	withCredHost(t, "")
	path := filepath.Join(t.TempDir(), "config.json")
	useConfig(t, path)
	err := forge.CheckForgeHost("example.ghe.com")
	if !errors.Is(err, model.ErrNoForgeHost) || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "\n") {
		t.Fatalf("error %v, want one line naming %s", err, path)
	}
	if got := cmdConfig(context.Background(), globals{}, []string{"missing"}); got == nil || got.Error() != err.Error() {
		t.Fatalf("ebac config missing says %v, want %v", got, err)
	}
	file := err.Error()[strings.Index(err.Error(), "{"):]
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(file, hostPlaceholder, "example.ghe.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	useConfig(t, path)
	if err := forge.CheckForgeHost("example.ghe.com"); err != nil {
		t.Fatalf("the pasted file does not configure the host: %v", err)
	}
	if err := cmdConfig(context.Background(), globals{}, []string{"missing"}); err != nil {
		t.Fatalf("ebac config missing with the pasted file: %v", err)
	}
	c, err := loadDaemonConfig(path)
	if err != nil || !reflect.DeepEqual(c, DefaultDaemonConfig()) || len(c.Budget.Credentials) != 1 {
		t.Fatalf("limits %+v (%v), want the built-in ones %+v", c, err, DefaultDaemonConfig())
	}
}

// With a config file the error is only the line to add to it. RED if it offers a whole file, which would replace what
// the file already holds.
func TestAConfigFileWithoutAForgeHostPrintsOnlyTheLine(t *testing.T) {
	withCredHost(t, "")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"trusted":{"forge_hosts":["github.com"],"forge_creds":{"github.com":"anonymous"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	useConfig(t, path)
	err := forge.CheckForgeHost("example.ghe.com")
	if !errors.Is(err, model.ErrNoForgeHost) || !strings.HasSuffix(err.Error(), path+`: "trusted": {"forge_hosts":["`+hostPlaceholder+`"]}`) || strings.Contains(err.Error(), "budget") {
		t.Fatalf("error %v", err)
	}
}

func TestAConfiguredForgeHostNeedsNoHelp(t *testing.T) {
	withCredHost(t, "")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"trusted":{"forge_hosts":["example.ghe.com"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	useConfig(t, path)
	if forge.CredHost() != "example.ghe.com" || forge.CredHostHelp() != "" || forge.CheckForgeHost("example.ghe.com") != nil {
		t.Fatalf("host %q, help %q", forge.CredHost(), forge.CredHostHelp())
	}
}
