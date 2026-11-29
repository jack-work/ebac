package form

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gluck/ebac/sdk/model"
)

// #85: a registration's declared critic.prs reach an EXISTING critic's form (add-only), once per declaration.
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

func recorded(w *model.Critic) string {
	if w.Runtime.DeclaredApplied == nil {
		return "<nil>"
	}
	return strings.Join(*w.Runtime.DeclaredApplied, ",")
}

// A PR newly declared on an existing critic is on the loaded critic (so the round's save writes it) and recorded;
// a seat-added PR is kept. RED at the unfixed load (nothing applied).
func TestDeclaredPRReachesExistingCritic(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(200)+`]}}}`)
	rt := &model.Runtime{DeclaredApplied: &[]string{"acme/widgets#100"}} // 100 applied at an earlier round
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`,`+pr(555)+`]}`, rt)
	if got := nums(w); got != "100,200,555" {
		t.Fatalf("prs %s, want 100,200,555 (200 declared, 555 seat-added kept)", got)
	}
	if got, pend := recorded(w), strings.Join(w.Runtime.DeclaredNew, ","); got != "acme/widgets#100" || pend != "acme/widgets#200" {
		t.Fatalf("recorded %s pending %s, want 100 applied, 200 pending its first read", got, pend)
	}
}

// A declared PR ebac already applied and later pruned (closed past grace) is NOT added back: it was applied once.
// RED if the record is ignored (every round would re-poll pruned PRs).
func TestPrunedDeclaredPRIsNotReAdded(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(900)+`]}}}`)
	rt := &model.Runtime{DeclaredApplied: &[]string{"acme/widgets#100", "acme/widgets#900"}}
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, rt)
	if got := nums(w); got != "100" {
		t.Fatalf("prs %s, want 100 (900 was applied, then pruned)", got)
	}
}

// Removed from the declaration, then declared again: applied again. RED if the record keeps stale keys.
func TestReDeclaredPRIsAppliedAgain(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`,
		&model.Runtime{DeclaredApplied: &[]string{"acme/widgets#100", "acme/widgets#300"}})
	if got := recorded(w); got != "acme/widgets#100" {
		t.Fatalf("recorded %s, want only what is declared now", got)
	}
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(300)+`]}}}`)
	w = load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, &w.Runtime)
	if got := nums(w); got != "100,300" {
		t.Fatalf("prs %s, want 100,300", got)
	}
}

// No record yet (the first round after this lands, and every critic the 1895e32 record covered): a declared PR on
// the form is recorded applied; one the form lacks is added and waits for its first read. An empty declaration still
// records (non-nil), so a later declaration is not mistaken for a seed.
func TestFirstRoundSeedsFromTheForm(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(900)+`]}},`+
		`"quiet":{"form":"@q","critic":{"name":"quiet"}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, nil)
	if got, rec, pend := nums(w), recorded(w), strings.Join(w.Runtime.DeclaredNew, ","); got != "100,900" ||
		rec != "acme/widgets#100" || pend != "acme/widgets#900" {
		t.Fatalf("seed: prs %s recorded %s pending %s", got, rec, pend)
	}
	q := load(t, "@q", `{"name":"quiet"}`, nil)
	if recorded(q) != "" {
		t.Fatalf("empty declaration recorded %q, want empty (non-nil)", recorded(q))
	}
	b, _ := json.Marshal(q.Runtime)
	var back model.Runtime
	_ = json.Unmarshal(b, &back)
	if back.DeclaredApplied == nil {
		t.Fatalf("an empty record does not survive the save: %s", b)
	}
	declare(t, `{"quiet":{"form":"@q","critic":{"name":"quiet","prs":[`+pr(400)+`]}}}`)
	q = load(t, "@q", `{"name":"quiet"}`, &back)
	if got := nums(q); got != "400" {
		t.Fatalf("after an empty seed, a new declaration: prs %s, want 400", got)
	}
}

// A declared PR ebac added is settled by the round that reads it: MERGED/CLOSED leaves the critic and is recorded
// applied (never added again, the ledger-front case: 9 of the 10 missing were long merged); OPEN stays and is
// recorded; one the round did not read stays pending. RED if SettleDeclared keeps a closed PR or forgets to record.
func TestRoundSettlesTheDeclaredPRsItAdded(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(127)+`,`+pr(144)+`,`+pr(150)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, nil)
	if got := nums(w); got != "100,127,144,150" {
		t.Fatalf("loaded prs %s", got)
	}
	snap := &model.Snapshot{PRs: map[model.PRKey]*model.PRState{
		"acme/widgets#100": {State: "OPEN"}, "acme/widgets#127": {State: "MERGED"}, "acme/widgets#144": {State: "OPEN"},
	}}
	if !w.SettleDeclared(snap) {
		t.Fatal("settle reported no change")
	}
	if got, rec, pend := nums(w), recorded(w), strings.Join(w.Runtime.DeclaredNew, ","); got != "100,144,150" ||
		rec != "acme/widgets#100,acme/widgets#127,acme/widgets#144" || pend != "acme/widgets#150" {
		t.Fatalf("settled: prs %s recorded %s pending %s", got, rec, pend)
	}
	// The next round's load (form saved without 127): 127 is not added back, 150 is still on the critic.
	b, _ := json.Marshal(criticConfig(w))
	w = load(t, "@lf", string(b), &w.Runtime)
	if got := nums(w); got != "100,144,150" {
		t.Fatalf("next round prs %s, want 100,144,150 (127 read merged, not re-added)", got)
	}
}

// Only the declared critic at its declared form: another name, or the same name at another form, is untouched,
// and nothing is applied with no registrations. RED if the guard goes.
func TestOnlyTheDeclaredCriticAtItsForm(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(200)+`]}}}`)
	rt := &model.Runtime{DeclaredApplied: &[]string{}}
	for _, c := range []struct{ id, name string }{{"@other", "watch-a"}, {"@lf", "someone-else"}} {
		w := load(t, c.id, `{"name":"`+c.name+`","prs":[`+pr(100)+`]}`, rt)
		if got := nums(w); got != "100" || w.Runtime.DeclaredApplied != rt.DeclaredApplied && recorded(w) != "" {
			t.Fatalf("%s at %s: prs %s recorded %s", c.name, c.id, got, recorded(w))
		}
	}
	ResetTrusted(filepath.Join(t.TempDir(), "absent.json"))
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, rt)
	if got := nums(w); got != "100" {
		t.Fatalf("no registrations: prs %s", got)
	}
}

// The round's save carries the added PR: mergeCritic(base = the form's key as loaded, mine = the loaded critic,
// theirs = the form unchanged) keeps it, and a seat's PR added mid-round is not lost. RED if the add happens after
// the critic config is built, or the base is the applied critic.
func TestSaveCarriesTheDeclaredPR(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(200)+`]}}}`)
	form := `{"name":"watch-a","prs":[` + pr(100) + `]}`
	w := load(t, "@lf", form, &model.Runtime{DeclaredApplied: &[]string{}})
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

// An unreadable declaration (critic not an object) leaves the critic and its record as they are: a record cleared
// here would add every declared PR back once the declaration reads again. RED if the error is ignored.
func TestUnreadableDeclarationKeepsTheRecord(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":"not an object"}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`,
		&model.Runtime{DeclaredApplied: &[]string{"acme/widgets#100", "acme/widgets#900"}})
	if got := recorded(w); got != "acme/widgets#100,acme/widgets#900" {
		t.Fatalf("recorded %s, want the record untouched", got)
	}
}

// #85 reopened (ledger-front 11-29: 10 of 29 declared PRs missing, all recorded applied, one of them OPEN): a declared
// PR that is NOT on the form when there is no record yet is added. RED at 1895e32 (the seed recorded it applied
// without adding it, so it was never added).
func TestSeedAddsADeclaredPRMissingFromTheForm(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(144)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, nil)
	if got := nums(w); got != "100,144" {
		t.Fatalf("seed: prs %s, want 100,144 (144 declared, never on the form)", got)
	}
}

// Review 85r B1: the round's plugin prunes a closed PR past its archive grace (or retires a 404) from the critic AND
// the snapshot, so a declared PR merged long ago is never in rep.Snapshot. It is settled (recorded applied) because
// the critic no longer holds it after Adopt, and the next load does not add it back. RED if SettleDeclared only
// looks at the snapshot (the key stays pending and is re-added every round).
func TestPluginPrunedDeclaredPRIsSettled(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(127)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`, nil)
	w.PRs = w.PRs[:1] // the plugin's prune: 127 gone from the critic it returns
	snap := &model.Snapshot{PRs: map[model.PRKey]*model.PRState{"acme/widgets#100": {State: "OPEN"}}}
	if !w.SettleDeclared(snap) {
		t.Fatal("settle reported no change")
	}
	if rec, pend := recorded(w), strings.Join(w.Runtime.DeclaredNew, ","); rec != "acme/widgets#100,acme/widgets#127" || pend != "" {
		t.Fatalf("recorded %s pending %s, want 127 applied", rec, pend)
	}
	b, _ := json.Marshal(criticConfig(w))
	w = load(t, "@lf", string(b), &w.Runtime)
	if got := nums(w); got != "100" {
		t.Fatalf("next round prs %s, want 100 (127 pruned, not re-added)", got)
	}
}

// Review 85r N1: a pending declared PR its seat removed before a round read it is applied, not added back.
func TestSeatRemovedPendingDeclaredPRStaysRemoved(t *testing.T) {
	declare(t, `{"watch-a":{"form":"@lf","critic":{"name":"watch-a","prs":[`+pr(100)+`,`+pr(144)+`]}}}`)
	w := load(t, "@lf", `{"name":"watch-a","prs":[`+pr(100)+`]}`,
		&model.Runtime{DeclaredApplied: &[]string{"acme/widgets#100"}, DeclaredNew: []string{"acme/widgets#144"}})
	if got, rec := nums(w), recorded(w); got != "100" || rec != "acme/widgets#100,acme/widgets#144" {
		t.Fatalf("prs %s recorded %s, want 144 applied and not re-added", got, rec)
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
