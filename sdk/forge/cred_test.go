package forge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
)

const fakeTok = "gho_FAKE0123456789abcdef"

// fakeCredExec routes every child (band-cred, gh, tomb) to TestCredHelperProcess.
// The first child arg after "--" is the scenario; the rest is the real argv.
func fakeCredExec(t *testing.T, scenario string) {
	t.Helper()
	orig := ExecCommandContext
	ExecCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=TestCredHelperProcess", "--", scenario, name}, args...)...)
	}
	t.Cleanup(func() { ExecCommandContext = orig })
}

func TestCredHelperProcess(t *testing.T) {
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) < 3 {
		return
	}
	scenario, bin, argv := args[1], args[2], args[3:]
	// band-cred token <name>
	if len(argv) == 2 && argv[0] == "token" {
		switch {
		case scenario == "stale":
			os.Stderr.WriteString("error: credential_stale:" + argv[1] + "\n")
			os.Exit(1)
		case argv[1] == CredGitHub || argv[1] == CredTeams:
			os.Stdout.WriteString(fakeTok + "\n")
			os.Exit(0)
		default:
			os.Stderr.WriteString("error: unknown credential " + argv[1] + "\n")
			os.Exit(1)
		}
	}
	switch scenario {
	case "gh-env": // the fake gh reports what it was given
		b, _ := json.Marshal(map[string]string{"bin": bin, "argv": strings.Join(argv, " "),
			"GH_TOKEN": os.Getenv("GH_TOKEN"), "GH_ENTERPRISE_TOKEN": os.Getenv("GH_ENTERPRISE_TOKEN"), "GH_HOST": os.Getenv("GH_HOST")})
		os.Stdout.Write(b)
		os.Exit(0)
	case "tomb-fd": // the fake tomb reads its token from TOMB_AAD_TOKEN_FD
		if os.Getenv("TOMB_AAD_TOKEN_FD") != "3" {
			os.Stderr.WriteString("Error: TOMB_AAD_TOKEN_FD=" + os.Getenv("TOMB_AAD_TOKEN_FD") + "\n")
			os.Exit(1)
		}
		got, _ := io.ReadAll(os.NewFile(3, "aad-token"))
		if string(got) != fakeTok {
			os.Stderr.WriteString("Error: fd 3 held " + string(got) + "\n")
			os.Exit(1)
		}
		if strings.Contains(strings.Join(argv, " "), fakeTok) || strings.Contains(strings.Join(os.Environ(), " "), fakeTok) {
			os.Stderr.WriteString("Error: token leaked into argv or env\n")
			os.Exit(1)
		}
		os.Stdout.WriteString(`{"messages":[{"id":"1","messagetype":"RichText/Html","imdisplayname":"A","content":"fd-ok"}]}`)
		os.Exit(0)
	}
	os.Exit(2)
}

func TestCredTokenAndStale(t *testing.T) {
	ctx := context.Background()
	fakeCredExec(t, "ok")
	c := NewCred("band-cred", CredGitHub)
	if tok, err := c.Token(ctx); err != nil || tok != fakeTok {
		t.Fatalf("token = %q, %v", tok, err)
	}
	fakeCredExec(t, "stale")
	if tok, err := c.Token(ctx); err != nil || tok != fakeTok {
		t.Fatalf("a fresh cached token must be reused within Reuse: %q %v", tok, err)
	}
	c2 := NewCred("band-cred", CredGitHub)
	_, err := c2.Token(ctx)
	if err == nil || !strings.Contains(err.Error(), "band-cred login "+CredGitHub) {
		t.Fatalf("stale must tell the owner to sign in again: %v", err)
	}
}

func TestGHRunsWithTheHostsBandCredToken(t *testing.T) {
	ctx := context.Background()
	fakeCredExec(t, "gh-env")
	withCredHost(t, "example.ghe.com")
	g := NewGH("gh", "example.ghe.com")
	out, err := g.run(ctx, []string{"api", "user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if got["GH_ENTERPRISE_TOKEN"] != fakeTok || got["GH_TOKEN"] != fakeTok || got["GH_HOST"] != "example.ghe.com" {
		t.Fatalf("gh env: %v", got)
	}
	if strings.Contains(got["argv"], fakeTok) {
		t.Fatalf("token in argv: %q", got["argv"])
	}
	// Retargeting the host (the poller does) must not reuse another host's token.
	g.Host = "github.com"
	if _, err := g.run(ctx, []string{"api", "user"}, nil); err == nil || !strings.Contains(err.Error(), "no-credential-for-github.com") {
		t.Fatalf("a host without a credential must be refused, got %v", err)
	}
	// Control: the test seam really bypasses band-cred.
	g2 := NewGH("gh", "example.ghe.com")
	g2.NoCred = true
	out, _ = g2.run(ctx, []string{"api", "user"}, nil)
	if strings.Contains(string(out), fakeTok) {
		t.Fatal("NoCred still passed a token")
	}
}

// A shorthand PR (owner/repo#N) took the github.com default, which ebac cannot
// reach since phase 1: three critics failed every round (2026-10-24).
func TestShorthandPRResolvesToTheCredentialedForge(t *testing.T) {
	withCredHost(t, "example.ghe.com")
	ref, err := model.ParsePRRef("example-org/example-repo#64462")
	if err != nil {
		t.Fatal(err)
	}
	host, err := model.ForgeHost([]model.PRRef{ref}, CredHost())
	if err != nil || host != "example.ghe.com" {
		t.Fatalf("shorthand resolved to %q (%v); want example.ghe.com", host, err)
	}
	if err := CheckForgeHost(host); err != nil {
		t.Fatalf("credentialed host refused: %v", err)
	}
	// Control: an uncredentialed host is refused at creation, naming the fix.
	if err := CheckForgeHost("github.com"); err == nil || !strings.Contains(err.Error(), "full PR URL") {
		t.Fatalf("github.com accepted or unhelpful: %v", err)
	}
}

func withCredHost(t *testing.T, host string) {
	t.Helper()
	old, help := CredHost(), CredHostHelp()
	SetCredHost(host, "")
	t.Cleanup(func() { SetCredHost(old, help) })
}

// With no forge host configured the credential goes nowhere: no token is minted, no gh runs, nothing is dialled,
// and the error carries the core's help. RED if a built-in host or another fallback returns.
func TestNoForgeHostConfiguredSendsNothing(t *testing.T) {
	withCredHost(t, "")
	SetCredHost("", "how to configure one")
	orig := ExecCommandContext
	t.Cleanup(func() { ExecCommandContext = orig })
	ran := false
	ExecCommandContext = func(ctx context.Context, bin string, args ...string) *exec.Cmd {
		ran = true
		return orig(ctx, "false")
	}
	dialled := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { dialled = true }))
	defer srv.Close()
	for _, host := range []string{"", "example.ghe.com", "github.com"} {
		g := &GH{Bin: "gh", Host: host, Timeout: time.Minute, GitBase: srv.URL}
		_, runErr := g.run(context.Background(), []string{"api", "user"}, nil)
		_, headsErr := g.PullHeads(context.Background(), "o/r", []int{1})
		for what, err := range map[string]error{"run": runErr, "PullHeads": headsErr, "CheckForgeHost": CheckForgeHost(host)} {
			if !errors.Is(err, model.ErrNoForgeHost) || !strings.Contains(err.Error(), "how to configure one") {
				t.Errorf("%s with host %q: %v, want model.ErrNoForgeHost", what, host, err)
			}
		}
	}
	if ran || dialled {
		t.Fatalf("something was sent: exec %v, dial %v", ran, dialled)
	}
}

// ListPRs and CreateIssue take a repo as exactly owner/name. RED if either starts anything, band-cred or gh, for
// another value.
func TestARepoIsOwnerSlashName(t *testing.T) {
	withCredHost(t, "example.ghe.com")
	t.Setenv("EBAC_BAND_CRED_SOCKET", "")
	orig := ExecCommandContext
	t.Cleanup(func() { ExecCommandContext = orig })
	var started []string
	ExecCommandContext = func(ctx context.Context, bin string, _ ...string) *exec.Cmd {
		started = append(started, bin)
		return exec.CommandContext(ctx, "echo", "[]")
	}
	calls := map[string]func(g *GH, repo string) error{
		"ListPRs": func(g *GH, repo string) error {
			_, err := g.ListPRs(context.Background(), repo, "", "open", 1)
			return err
		},
		"CreateIssue": func(g *GH, repo string) error {
			_, err := g.CreateIssue(context.Background(), repo, "title", "body", nil)
			return err
		},
	}
	for name, call := range calls {
		for _, c := range []struct {
			repo string
			ok   bool
		}{
			{"acme/widget", true},
			{"acme_corp/widget.js", true},
			{"", false},
			{"acme", false},
			{"acme/", false},
			{"/widget", false},
			{"example.com/acme/widget", false},
			{"https://example.com/acme/widget", false},
			{"git@example.com:acme/widget", false},
			{"acme/widget\n", false},
		} {
			for _, noCred := range []bool{true, false} {
				started = nil
				g := NewGH("gh", "example.ghe.com")
				g.NoCred, g.WriteGap = noCred, 0
				err := call(g, c.repo)
				switch {
				case !c.ok && (err == nil || len(started) != 0):
					t.Errorf("%s %q: err %v, started %v; want a refusal and nothing started", name, c.repo, err, started)
				case c.ok && noCred && (err != nil || len(started) != 1 || started[0] != "gh"):
					t.Errorf("%s %q: err %v, started %v; want gh", name, c.repo, err, started)
				case c.ok && !noCred && (len(started) == 0 || started[0] != "band-cred"):
					t.Errorf("%s %q: started %v; want band-cred first", name, c.repo, started)
				}
			}
		}
	}
}
