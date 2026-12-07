package github

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/plugins/github/internal/ghcache"
	"github.com/jack-work/ebac/sdk/forge/forgetest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

//go:embed testdata/view/cases.json
var viewCases []byte

//go:embed testdata/view/gate-forge.json
var gateForge string

//go:embed testdata/view/gate-cache.json
var gateCache []byte

// viewCase is one converter case: the cache entity's gh for ref, and the
// state it must build (want) or the exact error it must give.
type viewCase struct {
	Name  string          `json:"name"`
	Ref   string          `json:"ref"`
	GH    json.RawMessage `json:"gh"`
	Want  json.RawMessage `json:"want"`
	Error string          `json:"error"`
}

// The converter, one case per row (testdata/view/cases.json): every field
// the cache holds lands where the forge read puts it, and an entity that is
// not the PR asked for is refused. RED if a field is dropped or misplaced,
// comment order or a digest drifts, bot judging changes, a trimmed thread
// set reads complete, or a wrong entity is accepted.
func TestStateFromCacheCases(t *testing.T) {
	var cases []viewCase
	if err := json.Unmarshal(viewCases, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 15 {
		t.Fatalf("%d cases; the table has 15 (a lost row must not pass silently)", len(cases))
	}
	for _, c := range cases {
		ref, err := model.ParsePRRef(c.Ref)
		if err != nil {
			t.Fatalf("%s: ref: %v", c.Name, err)
		}
		st, err := stateFromCache(ref, c.GH)
		if c.Error != "" {
			if err == nil || err.Error() != c.Error {
				t.Errorf("%s: error %v, want %q (state %+v)", c.Name, err, c.Error, st)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		var want model.PRState
		if err := json.Unmarshal(c.Want, &want); err != nil {
			t.Fatalf("%s: want: %v", c.Name, err)
		}
		g, _ := json.Marshal(st)
		w, _ := json.Marshal(&want)
		if string(g) != string(w) {
			t.Errorf("%s:\n got %s\nwant %s", c.Name, g, w)
		}
	}
}

// liveExpect is what a live cache record must convert to (or the error it
// must give), written down from the record by hand.
type liveExpect struct {
	Ref            string `json:"ref"`
	State          string `json:"state"`
	IsDraft        bool   `json:"is_draft"`
	HeadSHA        string `json:"head_sha"`
	Threads        int    `json:"threads"`
	ThreadComments int    `json:"thread_comments"`
	Reviews        int    `json:"reviews"`
	Comments       int    `json:"comments"`
	Complete       bool   `json:"complete"`
	Error          string `json:"error"`
}

// The converter on live-shaped cache records: testdata/view/live-shaped holds
// shape-verbatim fakes of the cache's own entity forms (keys, nesting, types,
// counts and string lengths as recorded; names, ids and prose replaced;
// SOURCE.txt says so). EBAC_VIEW_LIVE points the same test at a directory of
// VERBATIM live records of the same layout, which stay out of this public
// repository (a private fleet check runs it there). RED if a real PR entity
// is refused or mis-read, or a real issue entity is accepted.
func TestStateFromCacheLiveRecords(t *testing.T) {
	dir := os.Getenv("EBAC_VIEW_LIVE")
	if dir == "" {
		dir = filepath.Join("testdata", "view", "live-shaped")
	}
	t.Logf("records: %s", dir)
	raw, err := os.ReadFile(filepath.Join(dir, "expect.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SOURCE.txt")); err != nil {
		t.Fatalf("live records without their source: %v", err)
	}
	var expect map[string]liveExpect
	if err := json.Unmarshal(raw, &expect); err != nil {
		t.Fatal(err)
	}
	if len(expect) == 0 {
		t.Fatal("expect.json names no live record")
	}
	for name, e := range expect {
		gh, err := os.ReadFile(filepath.Join(dir, name+".gh.json"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ref, err := model.ParsePRRef(e.Ref)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		st, err := stateFromCache(ref, gh)
		if e.Error != "" {
			if err == nil || err.Error() != e.Error {
				t.Errorf("%s: error %v, want %q", name, err, e.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		tc := 0
		for _, th := range st.Threads {
			tc += len(th.Comments)
		}
		got := liveExpect{Ref: e.Ref, State: st.State, IsDraft: st.IsDraft, HeadSHA: st.HeadSHA, Threads: len(st.Threads),
			ThreadComments: tc, Reviews: len(st.Reviews), Comments: len(st.Comments), Complete: st.Complete}
		if got != e || st.Key != ref.Key() || !st.FromCache {
			t.Errorf("%s: got %+v (key %s, from_cache %v), want %+v", name, got, st.Key, st.FromCache, e)
		}
	}
}

// flatten is a PR state as path -> JSON value, thread comments keyed by id
// (so a comment one side lacks is one path, not a shifted list); from_cache
// and review_source are left out (markers, different by design).
func flatten(st *model.PRState) map[string]string {
	b, _ := json.Marshal(st)
	var v map[string]any
	_ = json.Unmarshal(b, &v)
	delete(v, "from_cache")
	delete(v, "review_source")
	out := map[string]string{}
	var walk func(path string, x any)
	walk = func(path string, x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, c := range t {
				walk(path+"."+k, c)
			}
		case []any:
			byID := len(t) > 0
			for _, c := range t {
				m, ok := c.(map[string]any)
				if !ok || m["id"] == nil {
					byID = false
				}
			}
			if !byID {
				j, _ := json.Marshal(t)
				out[path] = string(j)
				return
			}
			for _, c := range t {
				m := c.(map[string]any)
				walk(fmt.Sprintf("%s.%v", path, m["id"]), m)
			}
		default:
			j, _ := json.Marshal(t)
			out[path] = string(j)
		}
	}
	for k, c := range v {
		walk(k, c)
	}
	return out
}

// stateDiff names every path where the view's state differs from the
// forge's: "path: forge=X view=Y", "-" for a side that lacks it. A whole
// review, comment or thread one side lacks is one line (its id path).
func stateDiff(fs, vs *model.PRState) []string {
	f, v := flatten(fs), flatten(vs)
	roots := map[string]string{}
	for _, side := range []struct {
		mine, other map[string]string
		tag         string
	}{{f, v, "forge only"}, {v, f, "view only"}} {
		for p := range side.mine {
			if _, ok := side.other[p]; ok {
				continue
			}
			parts := strings.Split(p, ".")
			// the entity root: reviews.<id>, comments.<id>, threads.<id>.comments.<id>, threads.<id>
			root := p
			switch {
			case len(parts) >= 4 && parts[0] == "threads" && parts[2] == "comments":
				root = strings.Join(parts[:4], ".")
			case len(parts) >= 2 && (parts[0] == "reviews" || parts[0] == "comments" || parts[0] == "threads" || parts[0] == "pending_reviews"):
				root = strings.Join(parts[:2], ".")
			}
			roots[root+": "+side.tag] = ""
		}
	}
	var out []string
	for r := range roots {
		out = append(out, r)
	}
	for p, fv := range f {
		if vv, ok := v[p]; ok && vv != fv {
			out = append(out, fmt.Sprintf("%s: forge=%s view=%s", p, fv, vv))
		}
	}
	sort.Strings(out)
	return out
}

// The cutover gate: one PR as the forge read builds it and as the view
// builds it from the cache's entity (the cache's own builder, ghcache.GHOf,
// over the same PR) differ in EXACTLY the gaps view.go names: lower-case
// logins, bots by login only, no thread line or is_outdated, a long thread's
// opener. Reviews (COMMENTED included, by GitHub's id, digests) and our
// pending reviews match. A
// critic is cut over to a view only when these gaps do not matter to it; a
// field leaves this list only when the cache gains it. RED if the view
// loses any other field, or the cache gains one without this list changing.
func TestTheViewMatchesTheForgeReadExceptTheNamedGaps(t *testing.T) {
	d := newPRDir(t)
	d.put("7.json", gateForge)
	gh := forgetest.FakeGH(t, "prs-dir")
	sts, errs := gh.FetchPRs(context.Background(), refs(7))
	if errs[0] != nil {
		t.Fatal(errs[0])
	}
	var pr ghcache.PR
	if err := json.Unmarshal(gateCache, &pr); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ghcache.GHOf(&pr))
	view, err := stateFromCache(refs(7)[0], raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`author: forge="Alice-Dev" view="alice-dev"`,
		`comments.IC_c2.author: forge="Alice-Dev" view="alice-dev"`,
		`reviews.PRR_r2.author: forge="Carol" view="carol"`,
		`reviews.PRR_r3.is_bot: forge=true view=false`,
		`threads.PRRT_t1.comments.PRRC_a: forge only`,
		`threads.PRRT_t1.comments.PRRC_b.author: forge="Alice-Dev" view="alice-dev"`,
		`threads.PRRT_t1.comments.PRRC_d.author: forge="Alice-Dev" view="alice-dev"`,
		`threads.PRRT_t1.line: forge=68 view=0`,
		`threads.PRRT_t2.comments.PRRC_e.is_bot: forge=true view=false`,
		`threads.PRRT_t2.is_outdated: forge=true view=false`,
		`threads.PRRT_t2.line: forge=12 view=0`,
	}
	got := stateDiff(sts[0], view)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("forge vs view on the fixture:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// viewCritic is a view of the cache gh-cache over acme/widget PRs.
func viewCritic(ns ...int) model.Critic {
	return model.Critic{Name: "c", Mode: model.ModeReview, Cache: "gh-cache", View: true, PRs: refs(ns...)}
}

// cacheOwned is Request.Owned with each PR's gh as the cache holds it.
func cacheOwned(ghs map[int]string) map[string]map[string]json.RawMessage {
	out := map[string]map[string]json.RawMessage{}
	for n, g := range ghs {
		out[model.GHCachePRKey("acme/widget", n)] = map[string]json.RawMessage{"gh": json.RawMessage(g)}
	}
	return out
}

func entity(n int, head string) string {
	return fmt.Sprintf(`{"kind":"pr","number":%d,"url":"https://github.example/acme/widget/pull/%d","title":"t%d","state":"OPEN","author":"a","head":%q,"base":"main","updated_at":"2026-12-01T00:00:00Z","threads_total":0}`, n, n, n, head)
}

// A view round asks the forge NOTHING: every PR (a woken one that joins
// included) is built from the cache, and the round spends nothing. The
// forge holds every PR, so a read would succeed and be logged. RED if the
// view reads, probes or lists anything, or drops a PR.
func TestAViewRoundAsksTheForgeNothing(t *testing.T) {
	d := newPRDir(t)
	for n := 1; n <= 3; n++ {
		d.put(fmt.Sprintf("%d.json", n), prDoc(n, "hi", false))
	}
	gh := forgetest.FakeGH(t, "prs-dir")
	w := viewCritic(1, 2)
	w.DiscoverRepo, w.DiscoverAuthor = "acme/widget", "a"
	rep, err := Plugin{GH: gh}.Handle(context.Background(), plugin.Request{Op: plugin.OpRound, Critic: w, Me: "me",
		Wake: []string{"acme/widget#3"}, Owned: cacheOwned(map[int]string{1: entity(1, "h1"), 2: entity(2, "h2"), 3: entity(3, "h3")})})
	if err != nil {
		t.Fatal(err)
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("a view asked the forge: %q", calls)
	}
	if len(rep.Spend) != 0 {
		t.Fatalf("a view spent %+v; want nothing", rep.Spend)
	}
	if rep.Snapshot == nil || len(rep.Snapshot.PRs) != 3 {
		t.Fatalf("snapshot %+v; want PRs 1, 2 and the woken 3", rep.Snapshot)
	}
	for n, head := range map[int]string{1: "h1", 2: "h2", 3: "h3"} {
		st := rep.Snapshot.PRs[model.MakePRKey("acme", "widget", n)]
		if st == nil || st.HeadSHA != head || !st.FromCache {
			t.Fatalf("PR %d: %+v; want head %s from the cache", n, st, head)
		}
	}
	if rep.Critic.Runtime.LastError != "" {
		t.Fatalf("last error %q; want none", rep.Critic.Runtime.LastError)
	}
	// The control: the same critic, not a view, reads the woken PR from the forge.
	w.View = false
	if _, err := (Plugin{GH: gh}).Handle(context.Background(), plugin.Request{Op: plugin.OpRound, Critic: w, Me: "me",
		Wake: []string{"acme/widget#3"}}); err != nil {
		t.Fatal(err)
	}
	if calls := d.calls(); strings.Join(calls, "|") != "CALL 3 full" {
		t.Fatalf("control: calls %q; want the woken PR read (CALL 3 full)", calls)
	}
}

// A PR the cache does not hold is never read from the forge: it fails alone
// ("not in cache"), the scan is partial, and the round logs ALARM. One that
// had ended when last seen is carried quietly instead (the cache lets ended
// PRs go). RED if the view falls back to the forge, drops the alarm, or
// alarms on an ended PR.
func TestAPRTheCacheLacksIsAlarmedNeverReadFromTheForge(t *testing.T) {
	d := newPRDir(t)
	d.put("1.json", prDoc(1, "hi", false))
	d.put("2.json", prDoc(2, "hi", false))
	gh := forgetest.FakeGH(t, "prs-dir")
	rep := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(1, 2),
		Owned: cacheOwned(map[int]string{1: entity(1, "h1")})}, "me", rep)
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("the view read the forge for the PR the cache lacks: %q", calls)
	}
	if got, want := rep.Critic.Runtime.LastError, "1/2 PR fetches failed: acme/widget#2: not in cache gh-cache (no live entity form widget-pr-2)"; got != want {
		t.Fatalf("last error %q, want %q", got, want)
	}
	alarm := "c: ALARM 1 PR(s) not in cache gh-cache, never read from the forge: acme/widget#2"
	if !containsLine(rep.Log, alarm) {
		t.Fatalf("log %q; want the line %q", rep.Log, alarm)
	}
	if rep.Snapshot.Complete {
		t.Fatal("a scan missing a PR reads complete")
	}

	// The ended arm: PR 2 was merged when last seen.
	merged := &model.PRState{Key: model.MakePRKey("acme", "widget", 2), Owner: "acme", Repo: "widget", Number: 2, State: "MERGED",
		UpdatedAt: "2099-01-01T00:00:00Z", Complete: true, FromCache: true}
	rep = &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(1, 2),
		Snapshot: &model.Snapshot{PRs: map[model.PRKey]*model.PRState{merged.Key: merged}, Complete: true},
		Owned:    cacheOwned(map[int]string{1: entity(1, "h1")})}, "me", rep)
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("ended arm: the view read the forge: %q", calls)
	}
	if rep.Critic.Runtime.LastError != "" {
		t.Fatalf("ended arm: last error %q; want none", rep.Critic.Runtime.LastError)
	}
	for _, l := range rep.Log {
		if strings.Contains(l, "ALARM") {
			t.Fatalf("ended arm: alarmed: %q", l)
		}
	}
	if st := rep.Snapshot.PRs[merged.Key]; st == nil || st.State != "MERGED" || st.UpdatedAt != "2099-01-01T00:00:00Z" {
		t.Fatalf("ended arm: PR 2 is %+v; want its previous state carried", st)
	}
}

func containsLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func kinds(rep *plugin.Reply) []string {
	var out []string
	for _, e := range rep.Events {
		out = append(out, string(e.Kind))
	}
	return out
}

// A PR whose state source changed (forge last round, cache now) is
// re-baselined, not diffed: the cache names reviews differently, so a diff
// would report every review as newly submitted. Once both rounds are views
// a new review is reported again (the control). Pending reviews are not
// compared across the switch (the view cannot see the forge's). RED if the
// cutover round reports review_submitted or pending_review_gone, or a
// view-to-view round misses a new review.
func TestAPRWhoseSourceChangedIsRebaselinedNotReportedNew(t *testing.T) {
	d := newPRDir(t)
	d.put("7.json", gateForge)
	gh := forgetest.FakeGH(t, "prs-dir")
	sts, errs := gh.FetchPRs(context.Background(), refs(7))
	if errs[0] != nil {
		t.Fatal(errs[0])
	}
	d.calls()
	var pr ghcache.PR
	if err := json.Unmarshal(gateCache, &pr); err != nil {
		t.Fatal(err)
	}
	g := ghcache.GHOf(&pr)
	g.Pending = nil // a form from before the cache kept pending reviews: the switch must not read ours as submitted
	raw, _ := json.Marshal(g)
	rep := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(7), Snapshot: snapOf(sts),
		Owned: cacheOwned(map[int]string{7: string(raw)})}, "me", rep)
	if got, want := strings.Join(kinds(rep), " "), "thread_new"; got != want {
		t.Fatalf("cutover round events %q, want %q (no pending_review_gone: the view cannot see the pending review, it was not submitted)", got, want)
	}
	if e := rep.Events[0]; e.Tier != model.TierRecord || e.Detail != "1 unresolved thread(s) re-baselined: the previous round's detail was lost" {
		t.Fatalf("cutover thread_new %+v; want the record-tier re-baseline", e.Event)
	}

	// The control: view to view, a new review is reported.
	(*g.ReviewList)["PRR_r4"] = ghcache.SeenReview{Login: "erin", State: "APPROVED", At: "2026-12-03T00:00:00Z", Digest: ghcache.BodyDigest("")}
	raw, _ = json.Marshal(g)
	next := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(7), Snapshot: rep.Snapshot,
		Owned: cacheOwned(map[int]string{7: string(raw)})}, "me", next)
	if got, want := strings.Join(kinds(next), " "), "review_submitted"; got != want {
		t.Fatalf("view-to-view events %q, want %q", got, want)
	}
	if e := next.Events[0]; e.Author != "erin" || e.ReviewID != "PRR_r4" || e.Detail != "APPROVED" {
		t.Fatalf("review_submitted %+v; want erin's APPROVED", e.Event)
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("the view read the forge: %q", calls)
	}
}

// A view's state goes through the store between rounds (the detail on disk,
// the heads on the form) and the next view round still diffs it: a new
// thread comment and a new review are reported, nothing is re-baselined.
// The store must keep from_cache, or every view round looks like a cutover
// and reports nothing. RED if the store drops from_cache (written or read).
func TestAViewDiffsItsOwnStoredStateNextRound(t *testing.T) {
	d := newPRDir(t)
	gh := forgetest.FakeGH(t, "prs-dir")
	v1 := `{"kind":"pr","number":7,"url":"https://github.example/acme/widget/pull/7","title":"t","state":"OPEN","author":"alice","head":"h1","base":"main","updated_at":"2026-12-01T00:00:00Z","threads_total":1,
	  "threads":{"T1":{"path":"a.go","resolved":false,"last_by":"bob","n":1,"comments":{"C1":{"author":"bob","body":"fix","created_at":"2026-11-01T00:00:00Z","updated_at":"2026-11-01T00:00:00Z"}}}},
	  "reviews":{"bob":{"state":"CHANGES_REQUESTED","sha":"h1","at":"2026-11-01T00:00:00Z"}}}`
	v2 := `{"kind":"pr","number":7,"url":"https://github.example/acme/widget/pull/7","title":"t","state":"OPEN","author":"alice","head":"h1","base":"main","updated_at":"2026-12-02T00:00:00Z","threads_total":1,
	  "threads":{"T1":{"path":"a.go","resolved":false,"last_by":"carol","n":2,"comments":{"C1":{"author":"bob","body":"fix","created_at":"2026-11-01T00:00:00Z","updated_at":"2026-11-01T00:00:00Z"},
	    "C2":{"author":"carol","body":"and this","created_at":"2026-11-02T00:00:00Z","updated_at":"2026-11-02T00:00:00Z"}}}},
	  "reviews":{"bob":{"state":"CHANGES_REQUESTED","sha":"h1","at":"2026-11-01T00:00:00Z"},"erin":{"state":"APPROVED","sha":"h1","at":"2026-11-03T00:00:00Z"}}}`
	first := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(7), Owned: cacheOwned(map[int]string{7: v1})}, "me", first)
	stored, err := form.Stored(first.Snapshot)
	if err != nil {
		t.Fatal(err)
	}
	next := &plugin.Reply{}
	round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(7),
		Snapshot: &model.Snapshot{PRs: stored, Complete: true}, Owned: cacheOwned(map[int]string{7: v2})}, "me", next)
	if got, want := strings.Join(kinds(next), " "), "comment_new review_submitted"; got != want {
		t.Fatalf("second view round events %q, want %q (a re-baseline means the store lost from_cache)", got, want)
	}
	if e := next.Events[0]; e.Comment != "C2" || e.Author != "carol" {
		t.Fatalf("comment_new %+v; want carol's C2", e.Event)
	}
	if e := next.Events[1]; e.ReviewID != "cache:erin@2026-11-03T00:00:00Z" {
		t.Fatalf("review_submitted %+v; want erin's", e.Event)
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("the view read the forge: %q", calls)
	}
}

// A form whose review source flips (the list trimmed away to fit, then back;
// or review ids first read) keys its reviews differently: the view takes the
// reviews as they now stand instead of reporting each listed review as newly
// submitted. Through the store, as live. A review that is new while the
// source holds is still reported (the control; it also fails if the store
// drops review_source). RED if a flip reports review_submitted.
func TestAReviewSourceFlipIsRebaselinedNotReportedNew(t *testing.T) {
	d := newPRDir(t)
	gh := forgetest.FakeGH(t, "prs-dir")
	head := `"kind":"pr","number":7,"url":"https://github.example/acme/widget/pull/7","title":"t","state":"OPEN","author":"alice","head":"h1","base":"main","updated_at":"u","threads_total":0,
	  "reviews":{"carol":{"state":"APPROVED","sha":"h1","at":"2026-11-02T00:00:00Z","id":"PRR_b"}}`
	list := `"review_list":{"PRR_a":{"login":"bob","state":"COMMENTED","at":"2026-11-01T00:00:00Z","body":"see inline","digest":"1111111111111111"},
	  "PRR_b":{"login":"carol","state":"APPROVED","at":"2026-11-02T00:00:00Z","body":"","digest":"e3b0c44298fc1c14"}`
	withList := "{" + head + "," + list + "}}"
	trimmed := "{" + head + "}"
	more := "{" + head + "," + list + `,"PRR_c":{"login":"dave","state":"APPROVED","at":"2026-11-03T00:00:00Z","body":"","digest":"e3b0c44298fc1c14"}}}`
	var prev *model.Snapshot
	for i, step := range []struct{ gh, want string }{
		{withList, "pr_added"},
		// list -> verdicts: PRR_a gone from the view, nothing to report
		{trimmed, ""},
		// verdicts -> list: PRR_a back, NOT newly submitted
		{withList, ""},
		// the control: a review new while the list holds
		{more, "review_submitted"},
	} {
		rep := &plugin.Reply{}
		round(context.Background(), gh, plugin.Request{Op: plugin.OpRound, Critic: viewCritic(7), Snapshot: prev,
			Owned: cacheOwned(map[int]string{7: step.gh})}, "me", rep)
		if got := strings.Join(kinds(rep), " "); got != step.want {
			t.Fatalf("step %d: events %q, want %q", i, got, step.want)
		}
		stored, err := form.Stored(rep.Snapshot)
		if err != nil {
			t.Fatal(err)
		}
		prev = &model.Snapshot{PRs: stored, Complete: true}
	}
	if calls := d.calls(); len(calls) != 0 {
		t.Fatalf("the view read the forge: %q", calls)
	}
}
