package ghcache

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gluck/ebac/sdk/prbody"
)

// #92s: the evidence generator fills the proof of build from the merge pipelines finished at the head. The
// unmapped-prose check is reverted (a live-record check: exact-line matching did not
// discriminate a lost line from a re-layout); its replacement is #92s2. Synthesized fixtures only (the
// five-line test template of prbody_test.go).

const lostLine = "Tests: green at abc1234 (run 1234567): 12 passed."

// ghLost is ghOld with an evidence line no slot holds (the 12-02 loss's shape: a "Tests:" line).
const ghLost = ghOld + "\n" + lostLine + "\n"

// The revert of the exact-line unmapped check: a pulled body whose line no slot holds renders as before #92s
// (no unmapped alarm, the edit written); #92s2 brings the token rule.
func TestPB92sRevertAPulledLineNoSlotHoldsNoLongerBlocks(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.enrol()
	r.settleThen(prbody.Values{"summary": []string{"old change"}, "risk": "none - internal", "na": false})
	if len(r.gh.mutations) != 1 {
		t.Fatalf("mutations %v alarms %v", r.gh.mutations, alarms(r.e))
	}
	for _, a := range alarms(r.e) {
		if strings.HasPrefix(a, "unmapped.") {
			t.Fatalf("an unmapped alarm after the revert: %v", alarms(r.e))
		}
	}
}

// The evidence generator (#71gg proof slot of mergeSchema: pipelines "Rust PR", "Runtime PR").

const genHead = "0123456789abcdef0123456789abcdef01234567"

func genRig(t *testing.T, checks map[string]*Check) *pbRig {
	r := newPBRig(t, ghOld)
	r.schema = mergeSchema(t)
	r.g = GH{Head: genHead, Checks: checks}
	r.enrol()
	return r
}

var genEdit = prbody.Values{"summary": []string{"old change"}, "risk": "none - old", "na": false}

// A pipeline that finished at the head with a run: its proof is generated, rendered once, set on the form.
func TestPB92sAFinishedPipelineIsTheProofOfBuild(t *testing.T) {
	r := genRig(t, map[string]*Check{"Rust PR": {State: "pass", RunID: 1234567}, "Runtime PR": {State: "fail", RunID: 7654321}, "Other": {State: "pass", RunID: 1111111}})
	set := r.settleThen(genEdit)
	want := "Rust PR: ADO run 1234567 at 0123456789ab, pass; Runtime PR: ADO run 7654321 at 0123456789ab, fail"
	if !reflect.DeepEqual(r.gh.mutations, []string{"updatePullRequest"}) || !strings.Contains(r.gh.body, "\nProof: "+want+"\n") {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
	v := prbody.Values{"summary": []string{"old change"}, "risk": "none - old", "na": false, "proof": want}
	jsonEq(t, set, v)
	if len(r.e.Alarms) != 0 {
		t.Fatalf("alarms %v", alarms(r.e))
	}
	// The form showing it, the same checks: nothing more is written.
	r.now = r.now.Add(PBSettle)
	r.round(v, yes())
	if len(r.gh.mutations) != 1 {
		t.Fatalf("written again: %v", r.gh.mutations)
	}
}

// Pending, cancelled or run-less pipelines generate nothing: the form at its base renders nothing.
func TestPB92sNoFinishedPipelineGeneratesNothing(t *testing.T) {
	r := genRig(t, map[string]*Check{"Rust PR": {State: "pending", RunID: 1234567}, "Runtime PR": {State: "pass"}})
	r.settleThen(genEdit)
	if len(r.gh.mutations) != 0 || strings.Contains(r.gh.body, "ADO run") {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
	r2 := genRig(t, map[string]*Check{"Rust PR": {State: "cancelled", RunID: 1234567}})
	r2.settleThen(genEdit)
	if len(r2.gh.mutations) != 0 {
		t.Fatalf("a cancelled run generated a proof: %v", r2.gh.mutations)
	}
}

// A seat's own proof is still set back, named, while the generator's value renders.
func TestPB92sASeatsProofIsRefusedAndTheGeneratedStands(t *testing.T) {
	r := genRig(t, map[string]*Check{"Rust PR": {State: "pass", RunID: 1234567}})
	edit := prbody.Values{"summary": []string{"old change"}, "risk": "none - old", "na": false, "proof": "run 9999999 at abcdef1"}
	r.settleThen(edit)
	if !strings.Contains(r.gh.body, "\nProof: Rust PR: ADO run 1234567 at 0123456789ab, pass\n") {
		t.Fatalf("body:\n%s", r.gh.body)
	}
	if _, up := r.e.Alarms["write-refused.prbody-proof"]; !up {
		t.Fatalf("alarms %v", alarms(r.e))
	}
}

// No merge rules, or a proof slot a seat writes: the generator stays out.
func TestPB92sTheGeneratorStaysOutWithoutMergeRulesOrOfASeatsSlot(t *testing.T) {
	g := GH{Head: genHead, Checks: map[string]*Check{"Rust PR": {State: "pass", RunID: 1234567}}}
	plain, err := prbody.Load(pbSchema(t))
	if err != nil {
		t.Fatal(err)
	}
	if k, v := proofOf(plain, g); k != "" || v != "" {
		t.Fatalf("no merge rules: %q %q", k, v)
	}
	raw := strings.Replace(string(mergeSchema(t)), `"writer":"generator"`, `"writer":""`, 1)
	seats, err := prbody.Load([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if k, v := proofOf(seats, g); k != "proof" || v != "" {
		t.Fatalf("a seat's slot: %q %q", k, v)
	}
	gen, err := prbody.Load(mergeSchema(t))
	if err != nil {
		t.Fatal(err)
	}
	if k, v := proofOf(gen, GH{Checks: g.Checks}); k != "proof" || v != "" {
		t.Fatalf("no head: %q %q", k, v)
	}
	if _, v := proofOf(gen, GH{Head: "abc", Checks: g.Checks}); v != "Rust PR: ADO run 1234567 at abc, pass" {
		t.Fatalf("a short head: %q", v)
	}
	if _, v := proofOf(gen, GH{Head: genHead, Checks: map[string]*Check{"Rust PR": {State: "pass"}, "Runtime PR": {State: "fail"}}}); v != "" {
		t.Fatalf("pipelines finished with no run id: %q", v)
	}
}

// An edit made on GitHub while a generated proof is pending (the seat's form at its base): GitHub's body is
// read into the form, not a conflict (the generator's value is not a seat's edit).
func TestPB92sAGitHubEditWithAPendingProofIsReadNotAConflict(t *testing.T) {
	r := genRig(t, map[string]*Check{"Rust PR": {State: "pass", RunID: 1234567}})
	r.gh.body = strings.Replace(ghOld, "none - old", "none - edited on GitHub", 1)
	set := r.round(genEdit, yes())
	if _, up := r.e.Alarms["conflict.prbody"]; up || set == nil || !strings.Contains(string(set), "none - edited on GitHub") {
		t.Fatalf("set %s alarms %v", set, alarms(r.e))
	}
}

// Review B1: a render deferred (the round's MaxWrites spent) sets nothing on the form; an edit on GitHub then is
// read into the form (not a conflict), and the next generated value is written with no write-refused alarm.
func TestPB92sADeferredRenderSetsNoProofOnTheForm(t *testing.T) {
	r := genRig(t, map[string]*Check{"Rust PR": {State: "pass", RunID: 1234567}})
	r.writes = MaxWrites
	if set := r.settleThen(genEdit); set != nil || len(r.gh.mutations) != 0 {
		t.Fatalf("deferred: set %s mutations %v", set, r.gh.mutations)
	}
	r.writes = 0
	r.gh.body = strings.Replace(ghOld, "none - old", "none - edited on GitHub", 1)
	set := r.round(genEdit, yes())
	if _, up := r.e.Alarms["conflict.prbody"]; up || !strings.Contains(string(set), "none - edited on GitHub") {
		t.Fatalf("after the deferral, a GitHub edit: set %s alarms %v", set, alarms(r.e))
	}
}

func TestPB92sAGeneratedValueChangedBeforeItLandsIsNotRefused(t *testing.T) {
	r := genRig(t, map[string]*Check{"Rust PR": {State: "pass", RunID: 1234567}})
	r.writes = MaxWrites
	r.settleThen(genEdit)
	r.writes = 0
	r.g.Checks["Rust PR"] = &Check{State: "pass", RunID: 2222222}
	r.now = r.now.Add(PBSettle)
	r.settleThen(genEdit)
	if len(r.gh.mutations) != 1 || !strings.Contains(r.gh.body, "ADO run 2222222") {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
	if len(r.e.Alarms) != 0 {
		t.Fatalf("alarms %v", alarms(r.e))
	}
}
