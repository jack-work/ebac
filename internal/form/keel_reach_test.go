package form

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// trust writes a trusted config with one critic's authority and points ebac at it.
func trust(t *testing.T, formID, authority string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.json")
	body := `{"trusted":{"critics":{"` + formID + `":{"authority":` + authority + `}}}}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetTrusted(p)
	t.Cleanup(func() { ResetTrusted(model.TrustedConfigPath) })
}

// A loaded keel critic writes only through the trusted reach: the form's writers never count, with or without a
// trusted authority. Production shape: the critic key a keel critic's form carries.
func TestLoadedKeelCriticTakesItsReachFromTheTrustedConfig(t *testing.T) {
	const id = "@000000a59578e0502343dbd0f6679c7c"
	formKey := `{"name":"keel-notes","mode":"keel","source":"keel-threads","write":true,` +
		`"keel":{"repo":"team/notes","paths":["**"],"waiting_on":["jack"],"writers":["*"]}}`
	cases := []struct {
		description string
		authority   string // "" = none in the trusted config
		repo        string
		paths       []string
		writers     []string
		noAuthority bool
	}{
		{"pinned: trusted repo, paths and writers replace the form's",
			`{"source":"keel-threads","mode":"keel","write":true,"keel_repo":"team/notes","keel_paths":["2026/12/07/pivot/**"],"keel_writers":["strategist"]}`,
			"team/notes", []string{"2026/12/07/pivot/**"}, []string{"strategist"}, false},
		{"authority without keel_repo: form repo for reading, no writer",
			`{"source":"keel-threads","mode":"keel","write":true}`,
			"team/notes", []string{"**"}, nil, false},
		{"no authority at all: not run, no writer",
			"", "team/notes", []string{"**"}, nil, true},
	}
	for _, c := range cases {
		if c.authority != "" {
			trust(t, id, c.authority)
		} else {
			ResetTrusted(filepath.Join(t.TempDir(), "absent.json"))
			t.Cleanup(func() { ResetTrusted(model.TrustedConfigPath) })
		}
		w := load(t, id, formKey, nil)
		if w.Keel.Repo != c.repo || !slices.Equal(w.Keel.Paths, c.paths) || !slices.Equal(w.Keel.Writers, c.writers) ||
			w.NoAuthority != c.noAuthority {
			t.Errorf("%s: repo %q paths %v writers %v no-authority %v", c.description, w.Keel.Repo, w.Keel.Paths, w.Keel.Writers, w.NoAuthority)
		}
		if c.authority != "" && !slices.Contains(w.FormIgnored, "keel.writers") {
			t.Errorf("%s: the form's writers were not named as ignored: %v", c.description, w.FormIgnored)
		}
	}
}
