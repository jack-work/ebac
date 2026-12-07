package form

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// #85/#88: a registration's declared critic.prs are the one source of truth for that critic's declared PRs.
// Production shape: a PR critic at its role form, prs declared in /etc/ebac/config.json registrations.

func declare(t *testing.T, regs string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(`{"registrations":`+regs+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetTrusted(p)
	t.Cleanup(func() { ResetTrusted(model.TrustedConfigPath) })
}

func pr(n int) string {
	return `{"owner":"acme","repo":"widgets","number":` + itoa(n) + `,"url":""}`
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// load is one round's load of the critic form: critic key and the runtime the last save wrote.
func load(t *testing.T, id string, critic string, runtime *model.Runtime) *model.Critic {
	t.Helper()
	keys := map[string]json.RawMessage{model.CriticKey: json.RawMessage(critic)}
	if runtime != nil {
		sys, _ := json.Marshal(map[string]any{"ebac": map[string]any{"runtime": runtime}})
		keys["system"] = sys
	}
	w, err := (&CriticForm{ID: id, Keys: keys}).Critic()
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func nums(w *model.Critic) string {
	var s []string
	for _, r := range w.PRs {
		s = append(s, itoa(r.Number))
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}

func origins(w *model.Critic) string {
	var s []string
	for k, o := range w.Runtime.PROrigin {
		s = append(s, strings.TrimPrefix(k, "acme/widgets#")+"="+o)
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}

func closedKeys(w *model.Critic) string { return strings.Join(w.Runtime.DeclaredClosed, ",") }

// A PR newly declared on an existing critic is on the loaded critic (so the round's save writes it) with origin
// declared; a PR its seat added stays, origin seat. RED if the declaration is not applied.
func TestDeclaredPRReachesExistingCritic(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(200)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(555)+`]}`, nil)
	if got, o := nums(w), origins(w); got != "100,200,555" || o != "100=declared,200=declared,555=seat" {
		t.Fatalf("prs %s origins %s", got, o)
	}
}

// A seat-added PR survives a configuration change; only declared-origin PRs follow the configuration.
// RED if a config change drops PRs it never declared.
func TestSeatPRSurvivesAConfigChange(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(555)+`]}`, nil)
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(300)+`]}}}`)
	w = load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(555)+`]}`, &w.Runtime)
	if got, o := nums(w), origins(w); got != "300,555" || o != "300=declared,555=seat" {
		t.Fatalf("prs %s origins %s, want 300 (declared now) + 555 (seat); 100 left the config", got, o)
	}
}

// A declared PR the round's plugin pruned (closed past the archive grace, or gone) is recorded closed and is not
// re-seeded: not at the next load, not after an ebacd restart (the record is on the form). RED if SettleDeclared
// does not record it or the load ignores the record.
func TestClosedDeclaredPRIsNotReSeeded(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(127)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(127)+`]}`, nil)
	w.PRs = w.PRs[:1] // the plugin's prune: 127 gone from the critic it returns
	if !w.SettleDeclared() {
		t.Fatal("settle reported no change")
	}
	if c := closedKeys(w); c != "acme/widgets#127" {
		t.Fatalf("closed %q", c)
	}
	// A restart: a fresh process loads the saved form (prs 100) and the saved runtime.
	b, _ := json.Marshal(w.Runtime)
	var saved model.Runtime
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(criticConfig(w))
	w = load(t, "@lf", string(cfg), &saved)
	if got, c := nums(w), closedKeys(w); got != "100" || c != "acme/widgets#127" {
		t.Fatalf("after restart prs %s closed %q, want 100 and 127 still closed", got, c)
	}
	// Dropped from the config, the closed record goes too: declared again later it is a new PR.
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`]}}}`)
	w = load(t, "@lf", string(cfg), &w.Runtime)
	if c := closedKeys(w); c != "" {
		t.Fatalf("closed %q after the config dropped 127", c)
	}
}

// A seat-origin PR the plugin prunes is not recorded closed (the configuration never named it).
func TestPrunedSeatPRIsNotRecordedClosed(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(555)+`]}`, nil)
	w.PRs = w.PRs[:1]
	w.SettleDeclared()
	if c, o := closedKeys(w), origins(w); c != "" || o != "100=declared" {
		t.Fatalf("closed %q origins %s", c, o)
	}
}

// Only the declared critic at its declared form: another name, or the same name at another form, is untouched,
// and nothing is applied with no registrations. RED if the guard goes.
func TestOnlyTheDeclaredCriticAtItsForm(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(200)+`]}}}`)
	for _, c := range []struct{ id, name string }{{"@other", "watch-a"}, {"@lf", "someone-else"}} {
		w := load(t, c.id, `{"name":"`+c.name+`","prs":[`+pr(100)+`]}`, nil)
		if got := nums(w); got != "100" || w.Runtime.PROrigin != nil {
			t.Fatalf("%s at %s: prs %s origins %s", c.name, c.id, got, origins(w))
		}
	}
	ResetTrusted(filepath.Join(t.TempDir(), "absent.json"))
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, nil)
	if got := nums(w); got != "100" {
		t.Fatalf("no registrations: prs %s", got)
	}
}

// The round's save carries the added PR: mergeCritic(base = the form's key as loaded, mine = the loaded critic,
// theirs = the form unchanged) keeps it. RED if the add happens after the critic config is built.
func TestSaveCarriesTheDeclaredPR(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(200)+`]}}}`)
	form := `{"name":"watch-a","prs":[` + pr(100) + `]}`
	w := load(t, "@lf", form, nil)
	mine, err := json.Marshal(criticConfig(w))
	if err != nil {
		t.Fatal(err)
	}
	got, conflicts, err := mergeCritic(json.RawMessage(form), mine, json.RawMessage(form))
	if err != nil || len(conflicts) != 0 {
		t.Fatalf("merge: %v %v", err, conflicts)
	}
	var c model.Critic
	if err := json.Unmarshal(got, &c); err != nil {
		t.Fatal(err)
	}
	if n := nums(&c); n != "100,200" {
		t.Fatalf("written prs %s, want 100,200", n)
	}
}

// An unreadable declaration (critic not an object) leaves the critic and its record as they are: a cleared record
// would drop every declared PR's origin. RED if the error is ignored.
func TestUnreadableDeclarationKeepsTheRecord(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":"not an object"}}`)
	rt := &model.Runtime{PROrigin: map[string]string{"acme/widgets#100": "declared"}, DeclaredClosed: []string{"acme/widgets#900"}}
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, rt)
	if o, c := origins(w), closedKeys(w); o != "100=declared" || c != "acme/widgets#900" {
		t.Fatalf("origins %s closed %q, want the record untouched", o, c)
	}
}

// #88: critics.json is the one source of truth for declared PRs: a PR removed from the declaration leaves the
// critic at the next load. RED at ea8fed5 (declared prs were add-only).
func TestConfigRemovalLeavesTheCritic(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(200)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(200)+`]}`, nil)
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`]}}}`)
	w = load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(200)+`]}`, &w.Runtime)
	if got := nums(w); got != "100" {
		t.Fatalf("prs %s, want 100 (200 removed from the config)", got)
	}
}

// #88 folds #85b: whether a declared PR reached the critic is decided from the form as read. An add whose save was
// lost (the next load's form still lacks it) is added again. RED at ea8fed5 (recorded applied, never re-added).
func TestLostDeclaredAddIsAddedAgain(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(200)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, nil)
	w = load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, &w.Runtime) // the add did not land
	if got := nums(w); got != "100,200" {
		t.Fatalf("prs %s, want 100,200 (the lost add is re-added)", got)
	}
}
