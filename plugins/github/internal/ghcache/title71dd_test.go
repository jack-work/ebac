package ghcache

import (
	"encoding/json"
	"strings"
	"testing"
)

// #71dd (12-01): #71aa re-rendered issue bodies from praxis but never the
// title: split parents kept [0-1] while their n moved.

const praxisTitle = "[Effort ledger][0-1] One outcome"

const praxisSplitSpec = `{"topic":"Effort ledger","k":0,"n":3,"summary":"One outcome","delivers":"the ledger is live","status":"split",` +
	`"children":[{"number":51,"k":1,"summary":"a","status":"claimed"},{"number":52,"k":2,"summary":"b","status":"claimed"},{"number":53,"k":3,"summary":"c","status":"claimed"}]}`

func formTitle(t *testing.T, w *writeWorld) string {
	t.Helper()
	var g struct {
		Title string `json:"title"`
	}
	_ = json.Unmarshal(w.forms[IssueKey("acme/widget", 41)]["gh"], &g)
	return g.Title
}

// adopt -> the title and the body in one update, read back; nothing again
// while the praxis keys stand.
func TestPraxisAdoptWritesTheTitleWithTheBodyInOneUpdate(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	w.adopt(praxisSpec)
	r := w.next()
	if bodyEdits(w) != 1 || is.Title != praxisTitle || is.Body != rendered(t, praxisSpec) {
		t.Fatalf("%d updates, title %q, body %q (want 1, %q and the rendered body): log %v", bodyEdits(w), is.Title, is.Body, praxisTitle, r.Log)
	}
	if got := formTitle(t, w); got != praxisTitle {
		t.Fatalf("the form's gh.title is %q, want %q", got, praxisTitle)
	}
	w.next()
	if bodyEdits(w) != 1 {
		t.Fatalf("a round with the praxis keys unchanged updated the issue again (%d updates)", bodyEdits(w))
	}
}

// #71hh acceptance: a split to n = 3 re-renders the parent's title [0-3].
func TestPraxisSplitParentTitleRendersTheNewN(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	w.adopt(praxisSpec)
	w.next()
	w.adopt(praxisSplitSpec)
	w.next()
	if bodyEdits(w) != 2 || is.Title != "[Effort ledger][0-3] One outcome" {
		t.Fatalf("%d updates, title %q (want 2 and [Effort ledger][0-3] One outcome)", bodyEdits(w), is.Title)
	}
}

// Only the title is stale (the body already renders): the title is written.
func TestPraxisTitleAloneStaleIsWritten(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Body, is.UpdatedAt = rendered(t, praxisSpec), "2026-11-20T05:00:00Z"
	w.next() // the cache reads the rendered body
	w.adopt(praxisSpec)
	w.next()
	if bodyEdits(w) != 1 || is.Title != praxisTitle {
		t.Fatalf("%d updates, title %q (want 1 and %q)", bodyEdits(w), is.Title, praxisTitle)
	}
}

// A title edited on GitHub outside praxis since the cache read it: one
// conflict alarm and no write (neither title nor body), also in later
// rounds, until a seat acks it.
func TestPraxisTitleMovedOutsidePraxisAlarmsUntilAcked(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Title, is.UpdatedAt = "A person's title", "2026-11-30T23:55:00Z"
	w.adopt(praxisSpec)
	w.next()
	w.next()
	if bodyEdits(w) != 0 || is.Title != "A person's title" {
		t.Fatalf("the issue was updated over a title edited outside praxis (%d updates, title %q)", bodyEdits(w), is.Title)
	}
	k := IssueKey("acme/widget", 41)
	var sy map[string]any
	_ = json.Unmarshal(w.forms[k]["sync"], &sy)
	al, _ := sy["alarm"].(map[string]any)
	cf, _ := al["conflict"].(map[string]any)
	ta, ok := cf["title"].(map[string]any)
	if !ok {
		t.Fatalf("no sync.alarm.conflict.title on the form: %s", w.forms[k]["sync"])
	}
	if _, body := cf["body"]; body {
		t.Fatalf("a title conflict also raised conflict.body: %s", w.forms[k]["sync"])
	}
	ta["ack"] = true
	w.forms[k]["sync"] = mustJSON(sy)
	w.next()
	if bodyEdits(w) != 1 || is.Title != praxisTitle || is.Body != rendered(t, praxisSpec) {
		t.Fatalf("after the ack: %d updates, title %q (want one update writing %q and the body)", bodyEdits(w), is.Title, praxisTitle)
	}
	if s := string(w.forms[k]["sync"]); strings.Contains(s, `"conflict"`) {
		t.Fatalf("the conflict alarm stayed after the write: %s", s)
	}
}

// GitHub keeps another title than the one written: write-refused, judged
// (not re-sent every round) until the praxis keys move.
func TestPraxisTitleReadBackOtherThanWrittenIsRefused(t *testing.T) {
	w, _ := bodyWorld(t, "our-author")
	w.gh.wr.titleTaken = "A title GitHub kept"
	w.adopt(praxisSpec)
	w.next()
	w.next()
	if bodyEdits(w) != 1 {
		t.Fatalf("%d updates over two rounds, want 1", bodyEdits(w))
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); !strings.Contains(s, "the title read back from GitHub is not the one written") {
		t.Fatalf("no write-refused alarm for the title read back: %s", s)
	}
}

// A rendered title that names an internal term is never sent (the body alone
// is clean: the summary is only in the title).
func TestPraxisTitleNamingAnInternalTermIsNotWritten(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	term := "widget" + "box" // an internal term the disclosure check refuses (the test list)
	w.adopt(strings.Replace(praxisSpec, `"One outcome"`, `"One outcome on `+term+`"`, 1))
	w.next()
	if bodyEdits(w) != 0 || strings.Contains(is.Title, term) {
		t.Fatalf("a title naming an internal term was written (%d updates, title %q)", bodyEdits(w), is.Title)
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); !strings.Contains(s, "write-refused") || !strings.Contains(s, "internal term") {
		t.Fatalf("no write-refused alarm naming the internal term: %s", s)
	}
}

// Review B1: a title conflict holds through later praxis changes until acked
// (the last-read fallback follows GitHub once the person's title is read).
func TestPraxisTitleConflictHoldsAcrossLaterPraxisChanges(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Title, is.UpdatedAt = "A person's title", "2026-11-30T23:55:00Z"
	w.adopt(praxisSpec)
	w.next()
	w.adopt(strings.Replace(praxisSpec, `"One outcome"`, `"One outcome, renamed"`, 1))
	w.next()
	w.adopt(strings.Replace(praxisSpec, `"One outcome"`, `"One outcome, renamed again"`, 1))
	w.next()
	if bodyEdits(w) != 0 || is.Title != "A person's title" {
		t.Fatalf("an unacked title conflict was written over (%d updates, title %q)", bodyEdits(w), is.Title)
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); !strings.Contains(s, `"title"`) {
		t.Fatalf("the title conflict alarm is gone: %s", s)
	}
}

// Review B1/Q3: with a title and a body conflict pending, acking only the
// body writes nothing; acking the title too renders both.
func TestPraxisBodyAckAloneDoesNotWriteOverAPendingTitleConflict(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Title, is.UpdatedAt = "A person's title", "2026-11-30T23:55:00Z"
	w.adopt(praxisSpec)
	w.next() // conflict.title
	is.Body, is.UpdatedAt = "A person's body.\n", "2026-11-30T23:58:00Z"
	moved := strings.Replace(praxisSpec, `"the ledger is live"`, `"the ledger is live and read back"`, 1)
	w.adopt(moved)
	w.next()
	k := IssueKey("acme/widget", 41)
	ack := func(field string) {
		var sy map[string]any
		_ = json.Unmarshal(w.forms[k]["sync"], &sy)
		a, ok := sy["alarm"].(map[string]any)["conflict"].(map[string]any)[field].(map[string]any)
		if !ok {
			t.Fatalf("no sync.alarm.conflict.%s to ack: %s", field, w.forms[k]["sync"])
		}
		a["ack"] = true
		w.forms[k]["sync"] = mustJSON(sy)
	}
	ack("body")
	w.next()
	w.next()
	if bodyEdits(w) != 0 || is.Title != "A person's title" || is.Body != "A person's body.\n" {
		t.Fatalf("acking the body alone wrote over the title conflict (%d updates, title %q, body %q)", bodyEdits(w), is.Title, is.Body)
	}
	ack("title")
	w.next()
	if bodyEdits(w) != 1 || is.Title != praxisTitle || is.Body != rendered(t, moved) {
		t.Fatalf("after both acks: %d updates, title %q (want one update writing the render)", bodyEdits(w), is.Title)
	}
}

// Review r2 B1: a title and a body edited in one read window raise both
// conflicts; acking the body alone writes nothing, both acks render.
func TestPraxisTitleAndBodyEditedTogetherNeedBothAcks(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Title, is.Body, is.UpdatedAt = "A person's title", "A person's body.\n", "2026-11-30T23:55:00Z"
	w.adopt(praxisSpec)
	w.next()
	k := IssueKey("acme/widget", 41)
	ack := func(field string) {
		var sy map[string]any
		_ = json.Unmarshal(w.forms[k]["sync"], &sy)
		a, ok := sy["alarm"].(map[string]any)["conflict"].(map[string]any)[field].(map[string]any)
		if !ok {
			t.Fatalf("no sync.alarm.conflict.%s: %s", field, w.forms[k]["sync"])
		}
		a["ack"] = true
		w.forms[k]["sync"] = mustJSON(sy)
	}
	ack("body")
	w.next()
	w.next()
	if bodyEdits(w) != 0 || is.Title != "A person's title" {
		t.Fatalf("the body ack alone wrote over the person's title (%d updates, title %q)", bodyEdits(w), is.Title)
	}
	ack("title")
	w.next()
	if bodyEdits(w) != 1 || is.Title != praxisTitle || is.Body != rendered(t, praxisSpec) {
		t.Fatalf("after both acks: %d updates, title %q", bodyEdits(w), is.Title)
	}
}

// A held conflict is judged once: with the praxis keys unchanged, later
// rounds force no deep read of the issue (review #71aa B1/N1, kept by the hold).
func TestPraxisConflictHeldForcesNoDeepReadUntilThePraxisKeysMove(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	is.Body, is.UpdatedAt = "A person edited it on GitHub.\n", "2026-11-30T23:55:00Z"
	w.adopt(praxisSpec)
	w.next() // conflict.body, read deep for the praxis change
	before := len(w.gh.calls)
	w.next()
	w.next()
	deep := 0
	for _, q := range w.gh.calls[before:] {
		if strings.Contains(q, "issue(number:41){...I}") {
			deep++
		}
	}
	if deep != 0 {
		t.Fatalf("%d deep read(s) of the held issue over two rounds with the praxis keys unchanged, want 0", deep)
	}
}
