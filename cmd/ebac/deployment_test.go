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
	"github.com/jack-work/ebac/sdk/trigger"
)

const testOperator = "8:orgid:00000000-0000-0000-0000-0000000000c1"

func withCredHost(t *testing.T, host string) {
	t.Helper()
	old, help := forge.CredHost(), forge.CredHostHelp()
	forge.SetCredHost(host, "")
	t.Cleanup(func() { forge.SetCredHost(old, help) })
}

func useConfig(t *testing.T, content string) string {
	t.Helper()
	withCredHost(t, "")
	operator := trigger.Operator()
	t.Cleanup(func() { trigger.SetOperator(operator, "") })
	path := filepath.Join(t.TempDir(), "config.json")
	if content != "" {
		writeConfig(t, path, content)
	}
	form.ResetTrusted(path)
	t.Cleanup(func() { form.ResetTrusted(model.TrustedConfigPath) })
	configureDeployment()
	return path
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func missing(critics ...*model.Critic) string {
	if err := missingConfig(func() ([]*model.Critic, error) { return critics, nil }); err != nil {
		return err.Error()
	}
	return ""
}

var (
	teamsCritic = &model.Critic{Name: "t", Source: "teams-chat"}
	keelCritic  = &model.Critic{Name: "k", Source: "keel-threads"}
)

// Without a config file ebac config missing, and each error that names a missing value, print one whole file to paste:
// with the values filled in it configures both of them AND the limits that applied while there was no file. RED if the
// file it prints leaves the account unmetered or a value out.
func TestNoConfigFilePrintsAWholeFileWithTheLimits(t *testing.T) {
	path := useConfig(t, "")
	help := missing(teamsCritic)
	if !strings.Contains(help, path) || strings.Contains(help, "\n") {
		t.Fatalf("%q, want one line naming %s", help, path)
	}
	hostErr, operatorErr := forge.CheckForgeHost("example.ghe.com"), trigger.Teams().CheckOperator()
	if !errors.Is(hostErr, model.ErrNoForgeHost) || !strings.HasSuffix(hostErr.Error(), help) {
		t.Fatalf("host error %v", hostErr)
	}
	if !errors.Is(operatorErr, trigger.ErrNoOperator) || !strings.HasSuffix(operatorErr.Error(), help) {
		t.Fatalf("operator error %v", operatorErr)
	}
	file := help[strings.Index(help, "{"):]
	file = strings.NewReplacer(hostPlaceholder, "example.ghe.com", operatorPlaceholder, testOperator).Replace(file)
	writeConfig(t, path, file)
	form.ResetTrusted(path)
	configureDeployment()
	if got := missing(teamsCritic); got != "" || forge.CredHost() != "example.ghe.com" || trigger.Operator() != testOperator {
		t.Fatalf("after the paste: missing %q, host %q, operator %q", got, forge.CredHost(), trigger.Operator())
	}
	c, err := loadDaemonConfig(path)
	if err != nil || !reflect.DeepEqual(c, DefaultDaemonConfig()) || len(c.Budget.Credentials) != 1 {
		t.Fatalf("limits %+v (%v), want the built-in ones %+v", c, err, DefaultDaemonConfig())
	}
}

// With a config file only what it lacks and something needs is printed. RED if a whole file is offered, which would
// replace what the file holds, if a value it has is asked for again, or if a machine that reads github.com anonymously
// and no Teams is told that something is missing.
func TestAConfigFilePrintsOnlyWhatIsNeeded(t *testing.T) {
	const host, operator = `"forge_hosts":["` + hostPlaceholder + `"]`, `"operator_sender":"` + operatorPlaceholder + `"`
	const anonymous = `{"trusted":{"forge_hosts":["github.com"],"forge_creds":{"github.com":"anonymous"}}}`
	for _, c := range []struct {
		name, config string
		critic       *model.Critic
		want         string
	}{
		{"neither value", `{}`, teamsCritic, `"trusted": {` + host + `,` + operator + `}`},
		{"neither value, no Teams critic", `{}`, keelCritic, `"trusted": {` + host + `}`},
		{"every host anonymous, no Teams critic", anonymous, keelCritic, ""},
		{"every host anonymous, a Teams critic", anonymous, teamsCritic, `"trusted": {` + operator + `}`},
		{"github.com with no kind", `{"trusted":{"forge_hosts":["github.com"]}}`, keelCritic, `"trusted": {` + host + `}`},
		{"no operator", `{"trusted":{"forge_hosts":["example.ghe.com"]}}`, teamsCritic, `"trusted": {` + operator + `}`},
		{"no host", `{"trusted":{"operator_sender":"` + testOperator + `"}}`, teamsCritic, `"trusted": {` + host + `}`},
		{"both values", `{"trusted":{"forge_hosts":["example.ghe.com"],"operator_sender":"` + testOperator + `"}}`, teamsCritic, ""},
	} {
		path := useConfig(t, c.config)
		got := missing(c.critic)
		if !strings.HasSuffix(got, c.want) || (got == "") != (c.want == "") || strings.Contains(got, "budget") {
			t.Errorf("%s: %q, want it to end in %q", c.name, got, c.want)
		}
		if c.want != "" && !strings.Contains(got, path) {
			t.Errorf("%s: %q does not name %s", c.name, got, path)
		}
	}
}

// When the critics cannot be listed the operator counts as needed. RED if an unreachable figaro reads as nothing missing.
func TestMissingConfigWithoutTheCriticList(t *testing.T) {
	useConfig(t, `{"trusted":{"forge_hosts":["example.ghe.com"]}}`)
	if err := missingConfig(func() ([]*model.Critic, error) { return nil, errors.New("no figaro") }); err == nil || !strings.Contains(err.Error(), operatorPlaceholder) {
		t.Fatalf("got %v", err)
	}
}

// ebac config missing names a placeholder of the pasted text that is still in the file, wherever it stands. RED if a
// file pasted as it was printed, or with only one of its two host places filled in, reads as complete.
func TestAPlaceholderLeftInTheFileIsMissing(t *testing.T) {
	const operator = `"operator_sender":"` + testOperator + `"`
	for _, c := range []struct{ name, config, want string }{
		{"the host", `{"trusted":{"forge_hosts":["` + hostPlaceholder + `"],` + operator + `}}`, hostPlaceholder},
		{"the host of the limits only", `{"trusted":{"forge_hosts":["example.ghe.com"],` + operator + `},"budget":{"credentials":{"github:` + hostPlaceholder + `":{}}}}`, hostPlaceholder},
		{"the operator", `{"trusted":{"forge_hosts":["example.ghe.com"],"operator_sender":"` + operatorPlaceholder + `"}}`, operatorPlaceholder},
		{"control, none", `{"trusted":{"forge_hosts":["example.ghe.com"],` + operator + `}}`, ""},
	} {
		path := useConfig(t, c.config)
		err := cmdConfig(context.Background(), globals{}, []string{"missing"})
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), path+" still says "+c.want+":") {
			t.Errorf("%s: %v, want it to name %s in %s", c.name, err, c.want, path)
		}
	}
}
