package ghcache

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jack-work/ebac/sdk/prbody"
)

// #92s: the PR body renderer never drops prose silently (a line of a body taken in from outside whose facts the
// render would drop fails closed (#92s2: fact tokens, sdk/prbody/unmapped.go), judged on the final form against the exact body), and the evidence generator
// fills the proof of build from the merge pipelines finished at the head. Synthesized fixtures only (the
// five-line test template of prbody_test.go).

const lostLine = "Tests: green at abc1234 (run 1234567): 12 passed."

// ghLost is ghOld with an evidence line no slot holds (a past loss's shape: a "Tests:" line).
const ghLost = ghOld + "\n" + lostLine + "\n"

var lostEdit = prbody.Values{"summary": []string{"old change"}, "risk": "none - internal", "na": false}

func unmappedDetail(r *pbRig) string { return r.e.Alarms[AlarmUnmapped+"."+pbField].Detail }

func unmappedUp(r *pbRig) bool { _, up := r.e.Alarms[AlarmUnmapped+"."+pbField]; return up }

// Read into the form from GitHub, a line no slot holds: a seat's settled edit is not written, the line is named,
// and the same form is not read from GitHub again.
func TestPB92sAPulledLineNoSlotHoldsIsNamedAndNothingIsWritten(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.enrol()
	r.settleThen(lostEdit)
	if len(r.gh.mutations) != 0 || !unmappedUp(r) {
		t.Fatalf("written over a line no slot holds: mutations %v alarms %v", r.gh.mutations, alarms(r.e))
	}
	if d := unmappedDetail(r); !strings.HasPrefix(d, "1 line(s) of the body no slot holds") || !strings.Contains(d, `"Tests: green at abc1234 (run 1234567): 12 passed."`) {
		t.Fatalf("detail %q", d)
	}
	if !reflect.DeepEqual(r.e.PB.Intake, []string{lostLine}) {
		t.Fatalf("intake %q (want narrowed to the line the read values do not carry)", r.e.PB.Intake)
	}
	reads := r.gh.reads
	r.now = r.now.Add(PBSettle)
	r.round(lostEdit, yes())
	if r.gh.reads != reads || len(r.gh.mutations) != 0 {
		t.Fatalf("the same refused form read again: %d reads (was %d), mutations %v", r.gh.reads, reads, r.gh.mutations)
	}
}

// A seat deleting a line its read values held is its edit: written, nothing named.
func TestPB92sASeatEditOfAHeldLineIsWritten(t *testing.T) {
	r := newPBRig(t, ghOld)
	r.enrol()
	r.settleThen(prbody.Values{"summary": []string{"a new change"}, "risk": "none - internal", "na": false})
	if len(r.gh.mutations) != 1 || unmappedUp(r) || r.e.PB.Intake != nil {
		t.Fatalf("mutations %v alarms %v intake %q", r.gh.mutations, alarms(r.e), r.e.PB.Intake)
	}
}

// A seat deleting a pulled line that carries a fact its read values held (#4242) is its edit, not a loss: the
// read is narrowed to the lines its own values' render does not carry, so the edit is written, nothing named.
func TestPB92sASeatEditOfAHeldFactLineIsWritten(t *testing.T) {
	r := newPBRig(t, strings.Replace(ghOld, "- old change", "- old change in #4242", 1))
	pulled := prbody.Values{"summary": []string{"old change in #4242"}, "risk": "none - old", "na": false}
	r.round(nil, yes())
	r.round(pulled, yes()) // the read lands on the form
	if r.e.PB == nil || string(r.e.PB.Base) != string(mustJSON(pulled)) {
		t.Fatalf("not enrolled: %+v", r.e.PB)
	}
	r.settleThen(prbody.Values{"summary": []string{"a new change"}, "risk": "none - internal", "na": false})
	if len(r.gh.mutations) != 1 || unmappedUp(r) || r.e.PB.Intake != nil {
		t.Fatalf("mutations %v alarms %v intake %q", r.gh.mutations, alarms(r.e), r.e.PB.Intake)
	}
}

// Once a slot holds the line, the body is written with it, and the intake and the alarm clear.
func TestPB92sTheLineMovedIntoASlotIsWrittenWithIt(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.enrol()
	r.settleThen(lostEdit)
	r.now = r.now.Add(PBSettle)
	r.settleThen(prbody.Values{"summary": []string{"old change", lostLine}, "risk": "none - internal", "na": false})
	if !reflect.DeepEqual(r.gh.mutations, []string{"updatePullRequest"}) || !strings.Contains(r.gh.body, "- "+lostLine+"\n") {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
	if unmappedUp(r) || r.e.PB.Intake != nil {
		t.Fatalf("alarms %v intake %q", alarms(r.e), r.e.PB.Intake)
	}
}

// A seat's ack drops the lines: the next render writes the body without them.
func TestPB92sAnAckDropsTheLinesAndWrites(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.enrol()
	r.settleThen(lostEdit)
	delete(r.e.Alarms, AlarmUnmapped+"."+pbField) // the core's ack loop deletes the acked alarm, then:
	pbAcked(r.e, AlarmUnmapped+"."+pbField)
	r.now = r.now.Add(PBSettle)
	r.round(lostEdit, yes())
	if len(r.gh.mutations) != 1 || strings.Contains(r.gh.body, "Tests: green") {
		t.Fatalf("mutations %v body:\n%s", r.gh.mutations, r.gh.body)
	}
}

// Another alarm's ack keeps the intake.
func TestPB92sAnotherAlarmsAckKeepsTheIntake(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.enrol()
	pbAcked(r.e, AlarmRenderLoop+"."+pbField)
	if !slicesContain(r.e.PB.Intake, lostLine) {
		t.Fatalf("intake %q", r.e.PB.Intake)
	}
}

func slicesContain(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// A seat that filled the form first from a foreign body: the lines its render drops are named; nothing written.
func TestPB92sASeatFirstFormOverAForeignBodyNamesTheLinesItDrops(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.settleThen(prbody.Values{"summary": []string{"old change"}, "risk": "none - old", "na": false})
	if len(r.gh.mutations) != 0 || !strings.Contains(unmappedDetail(r), "Tests: green") {
		t.Fatalf("mutations %v alarms %v", r.gh.mutations, alarms(r.e))
	}
}

// Review B4: a stamped body is taken in too (the stamp names the form, not the body): a line appended on GitHub
// after the create is named; a created body carried whole writes as before.
func TestPB92sAStampedBodyIsTakenInAndAnAppendedLineNamed(t *testing.T) {
	v := prbody.Values{"summary": []string{"old change"}, "risk": "none - old", "na": false}
	r := newPBRig(t, "")
	r.gh.body = ghLost + "\n" + r.stamp() + "\n"
	r.settleThen(v)
	if len(r.gh.mutations) != 0 || !strings.Contains(unmappedDetail(r), "Tests: green") {
		t.Fatalf("mutations %v alarms %v", r.gh.mutations, alarms(r.e))
	}
	c := newPBRig(t, "")
	c.gh.body = ghOld + "\n" + c.stamp() + "\n"
	c.settleThen(v)
	if unmappedUp(c) || c.e.PB.Intake != nil {
		t.Fatalf("a created body carried whole: alarms %v intake %q", alarms(c.e), c.e.PB.Intake)
	}
}

// Review B2: a seat value in the generator-only slot holds nothing: it is set back, and the line it carried is
// still named (judged on the final form).
func TestPB92sALineInAnEvidenceSlotIsStillNamed(t *testing.T) {
	r := newPBRig(t, ghLost)
	r.enrol()
	r.settleThen(prbody.Values{"summary": []string{"old change"}, "risk": "none - internal", "na": false, "proof": lostLine})
	if len(r.gh.mutations) != 0 || !unmappedUp(r) {
		t.Fatalf("mutations %v alarms %v", r.gh.mutations, alarms(r.e))
	}
	if _, up := r.e.Alarms["write-refused.prbody-proof"]; !up {
		t.Fatalf("the seat's evidence write not refused: alarms %v", alarms(r.e))
	}
}

// The alarm names at most MaxLostNamed lines and counts the rest.
func TestPB92sTheAlarmNamesFiveLinesAndCountsTheRest(t *testing.T) {
	body := ghOld
	for _, l := range []string{"lost run 1000001", "lost run 1000002", "lost run 1000003", "lost run 1000004", "lost run 1000005", "lost run 1000006", "lost run 1000007"} {
		body += "\n" + l + "\n"
	}
	r := newPBRig(t, body)
	r.enrol()
	r.settleThen(lostEdit)
	d := unmappedDetail(r)
	if len(r.e.PB.Intake) != 7 || !strings.HasPrefix(d, "7 line(s)") || !strings.Contains(d, `"lost run 1000005" and 2 more`) || strings.Contains(d, "lost run 1000006") {
		t.Fatalf("intake %q detail %q", r.e.PB.Intake, d)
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
