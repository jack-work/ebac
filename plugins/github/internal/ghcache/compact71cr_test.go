package ghcache

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// #71gg-cr: a created record whose ask still stands on the register stays in
// the cache's state for as long as the ask does (the issue CLI never
// withdraws it), so every created issue grew the state by ~350 B for good
// (gh-cache 12-05: 15 such records, title and url most of each). Once its
// form is held and the issue is ours, a record past CreatedTTL keeps only
// what the created path reads (state, issue, key, at, the praxis id, the queue fields):
// the ask is still answered "created", nothing is adopted or minted again.

// The embedded copy has the live records' shape (every field, value types,
// 12-hex ids, RFC 3339 nano times); the VERBATIM records live on the private
// side: the fleet runs this test over them by setting EBAC_LIVE_FIXTURES to a
// directory holding asked-creates.json (the gh-cache form's creates whose ask
// stands).
//
//go:embed testdata/shape-asked-creates.json
var shapeAskedCreates []byte

func liveAskedCreates(t *testing.T) ([]byte, string) {
	t.Helper()
	dir := os.Getenv("EBAC_LIVE_FIXTURES")
	if dir == "" {
		return shapeAskedCreates, "embedded shape copy"
	}
	b, err := os.ReadFile(filepath.Join(dir, "asked-creates.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b, dir
}

// compacted: the created path's fields are kept (the id too: a work entry's key is
// built from it), the creation-time ones gone.
func compacted(cr *Create) bool {
	return cr.Title == "" && cr.URL == "" && cr.Req == "" && cr.Repo == "" && cr.ID != "" &&
		cr.State == "created" && cr.Issue != 0 && cr.Key != "" && !cr.At.IsZero()
}

func TestAnAskedCreatedRecordIsCompactedOnceHeldPastADay(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	gh, st := &createGH{}, &State{}
	createRound(t, gh, st, ask(nil), t0, nil)
	createRound(t, gh, st, ask(nil), t0.Add(time.Minute), nil)
	kids := map[string]string{"repo-issue-1001": "@000000f1"}
	reads, muts := gh.reads, len(gh.mutations)
	c, n := createRound(t, gh, st, ask(nil), t0.Add(26*time.Hour), kids)
	cr := st.Creates[askID]
	if cr == nil || !compacted(cr) {
		t.Fatalf("held, ours, asked, a day old: not compacted: %+v", cr)
	}
	if s := regState(c, askID); s["state"] != "created" || s["issue"] != 1001 || s["form"] != "@000000f1" {
		t.Fatalf("the standing ask is no longer answered created: %v", c.reg)
	}
	c, n2 := createRound(t, gh, st, ask(nil), t0.Add(27*time.Hour), kids)
	if n != 0 || n2 != 0 || gh.reads != reads || len(gh.mutations) != muts || st.Creates[askID] == nil || !compacted(st.Creates[askID]) {
		t.Fatalf("a compacted record listed, minted or posted: writes %d %d, reads %d->%d, mutations %v, record %+v",
			n, n2, reads, gh.reads, gh.mutations, st.Creates[askID])
	}
	if s := regState(c, askID); s["state"] != "created" || s["issue"] != 1001 {
		t.Fatalf("a round after the compaction: %v", c.reg)
	}
}

// Rejecting witnesses: what a later mint needs is kept until the form is
// held, and a held record under a day keeps its fields.
func TestACreatedRecordNotYetHeldKeepsWhatItsMintNeeds(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	gh, st := &createGH{}, &State{}
	createRound(t, gh, st, ask(nil), t0, map[string]string{})
	createRound(t, gh, st, ask(nil), t0.Add(time.Minute), map[string]string{})
	_, n := createRound(t, gh, st, ask(nil), t0.Add(26*time.Hour), map[string]string{})
	cr := st.Creates[askID]
	if cr == nil || compacted(cr) || cr.Title == "" || cr.URL == "" || cr.ID == "" || n != 1 {
		t.Fatalf("an unheld record past a day: compacted or no mint: writes %d, %+v", n, cr)
	}
}

func TestAHeldCreatedRecordUnderADayIsKept(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	gh, st := &createGH{}, &State{}
	createRound(t, gh, st, ask(nil), t0, nil)
	createRound(t, gh, st, ask(nil), t0.Add(time.Minute), nil)
	kids := map[string]string{"repo-issue-1001": "@000000f1"}
	createRound(t, gh, st, ask(nil), t0.Add(23*time.Hour), kids)
	if cr := st.Creates[askID]; cr == nil || compacted(cr) || cr.Title == "" {
		t.Fatalf("held, under a day: compacted early: %+v", cr)
	}
}

// The live records (shape copy, or the verbatim private copy): every asked,
// held, ours record past a day is compacted, the state they take shrinks by
// more than half, and the round reads and writes nothing.
func TestTheLiveAskedCreateRecordsCompact(t *testing.T) {
	raw, source := liveAskedCreates(t)
	var creates map[string]*Create
	if err := json.Unmarshal(raw, &creates); err != nil || len(creates) == 0 {
		t.Fatalf("%s: %v (%d records)", source, err, len(creates))
	}
	before := len(mustJSON(creates))
	st := &State{Creates: creates, OurIssues: map[string]Ref{}}
	kids, asks := map[string]string{}, map[string]json.RawMessage{}
	var latest time.Time
	for id, cr := range creates {
		if cr.State != "created" {
			t.Fatalf("%s: record %s is %q, not created", source, id, cr.State)
		}
		kids[cr.Key] = "@" + id
		st.OurIssues[cr.Key] = Ref{Repo: cr.Repo, N: cr.Issue, Issue: true}
		asks[id] = ask(nil)[askID]
		if cr.At.After(latest) {
			latest = cr.At
		}
	}
	gh := &createGH{}
	c, n := createRound(t, gh, st, asks, latest.Add(CreatedTTL+time.Hour), kids)
	for id, cr := range st.Creates {
		if !compacted(cr) {
			t.Errorf("%s: record %s not compacted: %+v", source, id, cr)
		}
		if s := regState(c, id); s["state"] != "created" || s["issue"] != cr.Issue {
			t.Errorf("%s: record %s no longer answered created: %v", source, id, s)
		}
	}
	after := len(mustJSON(st.Creates))
	if n != 0 || gh.reads != 0 || len(gh.mutations) != 0 || after*2 >= before {
		t.Fatalf("%s: writes %d, reads %d, mutations %v, state %d -> %d B (want under half)", source, n, gh.reads, gh.mutations, before, after)
	}
	t.Logf("%s: %d records, %d -> %d B", source, len(creates), before, after)
}
