package ghcache

import (
	"strings"
	"testing"
)

// #71dd2 (12-01): #71dd re-renders title and body only when the praxis keys
// move, so an issue whose praxis changed under an older ebac (which rendered
// the body only) kept its stale GitHub title after the upgrade (split
// parents still [0-1]). An issue judged by an older renderer
// (Entity.Render below RenderEpoch) is read deep once (why "render", within
// the epoch slots) and judged again: an output GitHub already has settles
// with no write; another is written Expect-guarded; an outside edit alarms.

const praxisSplitTitle = "[Effort ledger][0-3] One outcome"

// oldBuildSplit leaves world w as an ebac before #71dd left it after a split
// to n = 3: GitHub has the split's body and the [0-1] title, the praxis keys
// are the split's and were judged then (praxis_seen), no title was rendered.
func oldBuildSplit(t *testing.T, w *writeWorld, is *Issue) *Entity {
	t.Helper()
	w.adopt(praxisSpec)
	w.next() // title [0-1] and body written
	k := IssueKey("acme/widget", 41)
	e := w.st.Entities[k]
	is.Body, is.UpdatedAt = rendered(t, praxisSplitSpec), "2026-12-01T05:00:00Z"
	w.adopt(praxisSplitSpec)
	e.PraxisSeen, e.PraxisBody = hash12(praxisSplitSpec), hash12(is.Body) // the old build's body write, judged
	w.next()                                                              // the cache reads GitHub's body (marks moved): nothing to render
	if bodyEdits(w) != 1 || is.Title != praxisTitle {
		t.Fatalf("setup: %d updates, title %q (want 1 and the stale %q)", bodyEdits(w), is.Title, praxisTitle)
	}
	e = w.st.Entities[k]
	e.PraxisTitle, e.Render = "", 0 // as the older ebac stored it: no title, no render epoch
	return e
}

// RED if an issue an older renderer judged is never read again, is read for
// another reason, keeps its stale title, or is read or written again after.
func TestAnIssueJudgedByAnOlderRendererIsReRenderedOnce(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	oldBuildSplit(t, w, is)
	r := w.next() // GitHub unchanged: only the render epoch reads it
	if got := whys(r); got[41] != "render" {
		t.Fatalf("deep %v, want #41 read as \"render\"", got)
	}
	if bodyEdits(w) != 2 || is.Title != praxisSplitTitle || is.Body != rendered(t, praxisSplitSpec) {
		t.Fatalf("%d updates, title %q (want 2 and %q, body unchanged): log %v", bodyEdits(w), is.Title, praxisSplitTitle, r.Log)
	}
	e := w.st.Entities[IssueKey("acme/widget", 41)]
	if b := w.forms[IssueKey("acme/widget", 41)]["cache"]; e == nil || !strings.Contains(string(b), `"render":5`) { // literal oracle: the stored render epoch, on its form's cache (#71gg D1; 2 since #157, 3 since #170, 4 position n, 5 titlen-b)
		t.Fatalf("after the re-render the entity stores %s, want render 5", b)
	}
	// The write moved GitHub's mark: the round after reads it for that (why
	// "mark"), never "render", and writes nothing; then nothing is read.
	r = w.next()
	if got := whys(r); got[41] == "render" || bodyEdits(w) != 2 {
		t.Fatalf("the round after: deep %v, %d updates (want no render read and 2)", got, bodyEdits(w))
	}
	if r = w.next(); len(r.Telemetry.Deep) != 0 || bodyEdits(w) != 2 {
		t.Fatalf("two rounds after: deep %v, %d updates (want none and 2)", whys(r), bodyEdits(w))
	}
}

// RED if an issue whose title and body GitHub already has as rendered is
// written, or is read again in the round after.
func TestAnOlderRendererIssueGitHubAlreadyHasIsSettledWithNoWrite(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	oldBuildSplit(t, w, is)
	is.Title = praxisSplitTitle // retitled by hand on GitHub; the marks do not move
	r := w.next()
	if got := whys(r); got[41] != "render" {
		t.Fatalf("deep %v, want #41 read as \"render\"", got)
	}
	if bodyEdits(w) != 1 {
		t.Fatalf("an issue GitHub already has as rendered was written (%d updates, want the setup's 1): log %v", bodyEdits(w), r.Log)
	}
	if r = w.next(); len(r.Telemetry.Deep) != 0 {
		t.Fatalf("the round after: deep %v, want none", whys(r))
	}
}

// RED if a title a person edited on GitHub since the older renderer wrote
// is overwritten instead of alarmed.
func TestAnOlderRendererIssueRetitledOutsidePraxisAlarmsAndIsNotWritten(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	e := oldBuildSplit(t, w, is)
	e.PraxisTitle = hash12(praxisTitle) // the title the cache last rendered (#71dd stores it)
	is.Title, is.UpdatedAt = "A person's title", "2026-12-01T06:00:00Z"
	r := w.next()
	if bodyEdits(w) != 1 || is.Title != "A person's title" {
		t.Fatalf("a title edited outside praxis was overwritten (%d updates, title %q): log %v", bodyEdits(w), is.Title, r.Log)
	}
	if s := string(w.forms[IssueKey("acme/widget", 41)]["sync"]); !strings.Contains(s, `"conflict":{"title"`) {
		t.Fatalf("no sync.alarm.conflict.title: %s", s)
	}
}

// RED if a refused re-render (another author's issue) leaves the render
// epoch unstamped, so the issue is read deep every round.
func TestAnOlderRendererIssueRefusedIsNotReadAgain(t *testing.T) {
	w, _ := bodyWorld(t, "someone-else")
	w.adopt(praxisSplitSpec)
	w.next()                                              // refused: not ours
	w.st.Entities[IssueKey("acme/widget", 41)].Render = 0 // as the older ebac stored it
	r := w.next()
	if got := whys(r); got[41] != "render" {
		t.Fatalf("deep %v, want #41 read as \"render\"", got)
	}
	for i := 0; i < 2; i++ {
		if r = w.next(); len(r.Telemetry.Deep) != 0 {
			t.Fatalf("round %d after the refusal: deep %v, want none", i, whys(r))
		}
	}
	if bodyEdits(w) != 0 {
		t.Fatalf("another author's issue was written (%d updates)", bodyEdits(w))
	}
}

// RED if a first render stores no render epoch (every issue would be read
// again at the next upgrade check) or a PR gains one.
func TestAFirstRenderStoresTheRenderEpochAndAPRNone(t *testing.T) {
	w, _ := bodyWorld(t, "our-author")
	w.adopt(praxisSpec)
	w.next()
	if e := w.st.Entities[IssueKey("acme/widget", 41)]; e.Render != 5 { // 2 since #157 (whole-path titles), 3 since #170 (split-piece stacks), 4 a piece's n from its issue 0, 5 titlen-b (position n vs stack n)
		t.Fatalf("an issue rendered now stores render %d, want 5", e.Render)
	}
	pw := newWriteWorld(t, explicitPRs)
	for k, e := range pw.st.Entities {
		if b := pw.forms[k]["cache"]; e == nil || strings.Contains(string(b), `"render"`) { // on its form's cache (#71gg D1)
			t.Fatalf("%s: a PR stores %s, want no render key", k, b)
		}
	}
}

// RED if an ended issue (closed, its form kept for ClosedTTL, no base, so
// never judged) is read deep every round for its older render epoch.
func TestAnEndedIssueOfAnOlderRendererIsNotReadForIt(t *testing.T) {
	w, is := bodyWorld(t, "our-author")
	w.adopt(praxisSpec)
	w.next()
	is.State, is.UpdatedAt = "CLOSED", "2026-12-01T07:00:00Z"
	w.next() // read closed: ended
	k := IssueKey("acme/widget", 41)
	if w.st.Entities[k] == nil || w.st.Entities[k].EndedAt.IsZero() {
		t.Fatalf("setup: #41 not ended after its close: %+v", w.st.Entities[k])
	}
	w.st.Entities[k].Render = 0 // as the older ebac stored it
	for i := 0; i < 2; i++ {
		if r := w.next(); len(r.Telemetry.Deep) != 0 {
			t.Fatalf("round %d: an ended issue was read deep: %v", i, whys(r))
		}
	}
}
