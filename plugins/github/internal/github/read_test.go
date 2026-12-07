package github

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/forge/forgetest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// prDoc is one PR as the single-PR query answered it: one thread whose comment says body, and a second reviews
// page when moreReviews.
func prDoc(n int, body string, moreReviews bool) string {
	return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{
  "number":%d,"url":"https://x/pull/%d","title":"t%d","state":"OPEN","isDraft":false,"merged":false,
  "reviewDecision":"","updatedAt":"2026-11-17T00:00:00Z","baseRefName":"main","author":{"login":"a","__typename":"User"},"headRefOid":"sha%d",
  "pending":{"nodes":[]},
  "reviews":{"pageInfo":{"hasNextPage":%v,"endCursor":"c%d"},"nodes":[{"id":"R%d","state":"COMMENTED","submittedAt":"t","body":"r","author":{"login":"x","__typename":"User"}}]},
  "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
  "reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
    {"id":"T%d","isResolved":false,"isOutdated":false,"path":"a.go","line":3,"comments":{"pageInfo":{"hasNextPage":false},"nodes":[
      {"id":"C%d","url":"u","body":%q,"state":"SUBMITTED","createdAt":"1","updatedAt":"1","author":{"login":"amy","__typename":"User"}}]}}]}
}}}}`, n, n, n, n, moreReviews, n, n, n, n, body)
}

func page2Doc(n int) string {
	return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{
  "number":%d,"url":"https://x/pull/%d","title":"t%d","state":"OPEN","isDraft":false,"merged":false,
  "reviewDecision":"","updatedAt":"2026-11-17T00:00:00Z","baseRefName":"main","author":{"login":"a","__typename":"User"},"headRefOid":"sha%d",
  "pending":{"nodes":[]},
  "reviews":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"id":"R%d-2","state":"APPROVED","submittedAt":"t","body":"r2","author":{"login":"x","__typename":"User"}}]},
  "comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},
  "reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}
}}}}`, n, n, n, n, n)
}

type prDir struct {
	t   *testing.T
	dir string
	log string
}

func newPRDir(t *testing.T) *prDir {
	d := &prDir{t: t, dir: t.TempDir()}
	d.log = filepath.Join(d.dir, "calls")
	t.Setenv("EBAC_FAKE_PRS", d.dir)
	t.Setenv("EBAC_FAKE_LOG", d.log)
	return d
}

func (d *prDir) put(name, doc string) {
	if err := os.WriteFile(filepath.Join(d.dir, name), []byte(doc), 0o644); err != nil {
		d.t.Fatal(err)
	}
}

// calls returns and forgets the logged calls.
func (d *prDir) calls() []string {
	b, _ := os.ReadFile(d.log)
	os.Remove(d.log)
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func refs(ns ...int) []model.PRRef {
	var out []model.PRRef
	for _, n := range ns {
		out = append(out, model.PRRef{Owner: "acme", Repo: "widget", Number: n})
	}
	return out
}

// Twelve PRs are two calls (forge.PRBatch to a query), not twelve; the one PR with a second reviews page costs one
// more call that asks only it; a PR that is gone fails alone.
func TestFetchPRsAliasesManyPRsIntoOneCall(t *testing.T) {
	d := newPRDir(t)
	var ns []int
	for n := 1; n <= 12; n++ {
		d.put(fmt.Sprintf("%d.json", n), prDoc(n, "hi", n == 3))
		ns = append(ns, n)
	}
	d.put("3.p2.json", page2Doc(3))
	ns = append(ns, 99) // no file: not found
	gh := forgetest.FakeGH(t, "prs-dir")
	sts, errs := gh.FetchPRs(context.Background(), refs(ns...))
	calls := d.calls()
	want := []string{"CALL 1,2,3,4,5,6,7,8,9,10 full", "CALL 11,12,99 full", "CALL 3 full"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %q; want %q", calls, want)
	}
	for i := 0; i < 12; i++ {
		if errs[i] != nil || sts[i] == nil || sts[i].Threads[fmt.Sprintf("T%d", i+1)] == nil || !sts[i].Complete {
			t.Fatalf("PR %d: err %v state %+v", i+1, errs[i], sts[i])
		}
	}
	if sts[2].Reviews["R3-2"] == nil || sts[2].Reviews["R3"] == nil {
		t.Fatalf("PR 3's second reviews page not folded in: %v", sts[2].Reviews)
	}
	if errs[12] == nil || !prGone.MatchString(errs[12].Error()) || sts[12] != nil {
		t.Fatalf("the gone PR: err %v state %v; want a not-found error the gone streak counts", errs[12], sts[12])
	}
	if sp := gh.Spent(); sp.Calls != 3 || sp.Points != 3 || sp.Remaining != 4999 {
		t.Fatalf("spend %+v; want 3 calls, 3 points (the fake charges 1 a call), 4999 left", sp)
	}
}

// probeRig is a 4-PR review critic over the prs-dir fake, and a round that runs read and checks the calls it made.
type probeRig struct {
	t  *testing.T
	d  *prDir
	gh *forge.GH
	w  *model.Critic
}

func newProbeRig(t *testing.T) *probeRig {
	d := newPRDir(t)
	for n := 1; n <= 4; n++ {
		d.put(fmt.Sprintf("%d.json", n), prDoc(n, "hi", false))
	}
	return &probeRig{t: t, d: d, gh: forgetest.FakeGH(t, "prs-dir"), w: &model.Critic{Name: "c", PRs: refs(1, 2, 3, 4)}}
}

func snapOf(sts []*model.PRState) *model.Snapshot {
	s := &model.Snapshot{PRs: map[model.PRKey]*model.PRState{}}
	for _, st := range sts {
		s.PRs[st.Key] = st
	}
	return s
}

var editsCall = regexp.MustCompile(`^CALL edits repos/acme/widget/pulls/([0-9]+)/comments\?since=[0-9TZ:-]+&per_page=1$`)

// withEdits is a round's calls over PRs 1-4: the probe, each PR's edits call, then rest.
func withEdits(rest ...string) []string {
	return append([]string{"CALL 1,2,3,4 probe", "CALL edits 1", "CALL edits 2", "CALL edits 3", "CALL edits 4"}, rest...)
}

// round runs read at clock at and checks its calls (an edits call written as "CALL edits <n>").
func (r *probeRig) round(prev *model.Snapshot, at time.Time, want ...string) []*model.PRState {
	r.t.Helper()
	clock = func() time.Time { return at }
	defer func() { clock = time.Now }()
	sts, errs := read(context.Background(), r.gh, r.w, prev, &plugin.Reply{})
	for i, err := range errs {
		if err != nil {
			r.t.Fatalf("PR %d: %v", i+1, err)
		}
	}
	got := r.d.calls()
	for i, c := range got {
		if m := editsCall.FindStringSubmatch(c); m != nil {
			got[i] = "CALL edits " + m[1]
		}
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		r.t.Fatalf("calls %q; want %q", got, want)
	}
	return sts
}

// mark is the critic's edits watermark; a round that set none fails the test.
func (r *probeRig) mark() time.Time {
	r.t.Helper()
	if r.w.Runtime.EditsSince == nil {
		r.t.Fatal("no edits watermark after a round")
	}
	return *r.w.Runtime.EditsSince
}

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// #84: a PR that does not move is never read in full again, however long it stays idle (the 2 h periodic full read
// of every PR cost ~22 GraphQL points a round on a 33-PR review critic). RED before #84: the round 3 h later read all.
func TestAnIdlePRIsNeverReadInFullAgain(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	quiet := r.round(snapOf(first), t0.Add(time.Hour), withEdits()...)
	later := r.round(snapOf(quiet), t0.Add(4*time.Hour), withEdits()...)
	for i := range later {
		if later[i] != first[i] {
			t.Fatalf("PR %d re-read while idle", i+1)
		}
	}
}

// A PR whose probe moved (a thread resolved) is read in full that round; the others are not.
func TestAMovedPRIsReadInFullAlone(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	r.d.put("2.json", strings.Replace(prDoc(2, "hi", false), `"isResolved":false`, `"isResolved":true`, 1))
	moved := r.round(snapOf(first), t0.Add(time.Hour), withEdits("CALL 2 full")...)
	if !moved[1].Threads["T2"].IsResolved || moved[0] != first[0] {
		t.Fatal("the resolved thread not read, or an unmoved PR re-read")
	}
	// A PR the previous snapshot lacks is read in full.
	r.round(snapOf(moved[:3]), t0.Add(2*time.Hour), withEdits("CALL 4 full")...)
}

// An edited review-THREAD comment moves no probe field: its PR's REST list of review comments changed since the last
// round is not empty, so that PR is read in full, alone, with the new body.
func TestAnEditedThreadCommentIsReadInFull(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	r.d.put("3.json", prDoc(3, "hi, edited", false))
	r.d.put("edits.3.json", `[{"id":7,"pull_request_url":"https://x/api/v3/repos/acme/widget/pulls/3","updated_at":"2026-11-29T12:30:00Z"}]`)
	sts := r.round(snapOf(first), t0.Add(time.Hour), withEdits("CALL 3 full")...)
	if got := sts[2].Threads["T3"].Comments[0].Body; got != "hi, edited" {
		t.Fatalf("PR 3's thread comment body %q; want the edit", got)
	}
	if sts[0] != first[0] || sts[1] != first[1] || sts[3] != first[3] {
		t.Fatal("an unedited PR was re-read")
	}
	// Control: the edit read, the next round reads nothing in full.
	os.Remove(filepath.Join(r.d.dir, "edits.3.json"))
	r.round(snapOf(sts), t0.Add(2*time.Hour), withEdits()...)
}

// An edited PR comment moves its updatedAt in the probe: that PR is read in full.
func TestAnEditedPRCommentIsReadInFull(t *testing.T) {
	r := newProbeRig(t)
	withComment := func(at string) string {
		return strings.Replace(prDoc(1, "hi", false), `"comments":{"pageInfo":{"hasNextPage":false},"nodes":[]}`,
			`"comments":{"pageInfo":{"hasNextPage":false},"nodes":[{"id":"IC1","url":"u","body":"note","createdAt":"1","updatedAt":"`+at+`","author":{"login":"amy","__typename":"User"}}]}`, 1)
	}
	r.d.put("1.json", withComment("2026-11-29T11:00:00Z"))
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	r.d.put("1.json", strings.Replace(withComment("2026-11-29T12:30:00Z"), `"body":"note"`, `"body":"note, edited"`, 1))
	r.round(snapOf(first), t0.Add(time.Hour), withEdits("CALL 1 full")...)
}

// A review body edited in place (the same id and state: a bot swapping its blocking finding) moves its
// lastEditedAt in the probe: that PR is read in full.
func TestAReviewBodyEditedInPlaceIsReadInFull(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	r.d.put("4.json", strings.Replace(prDoc(4, "hi", false), `"body":"r",`, `"body":"r, edited","lastEditedAt":"2026-11-29T12:30:00Z",`, 1))
	sts := r.round(snapOf(first), t0.Add(time.Hour), withEdits("CALL 4 full")...)
	if got := sts[3].Reviews["R4"].Body; got != "r, edited" {
		t.Fatalf("PR 4's review body %q; want the edit", got)
	}
}

// When the edits cannot be read (a PR's REST call fails) every PR is read in full; having read everything, the round
// moves the watermark to its start (less editSlack), and the next round asks per PR again and reads nothing.
func TestUnknownEditsReadEveryPRInFull(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	r.d.put("edits.fail", "")
	again := r.round(snapOf(first), t0.Add(time.Hour), "CALL 1,2,3,4 probe", "CALL edits 1", "CALL 1,2,3,4 full")
	if got, want := r.mark(), t0.Add(time.Hour-editSlack); !got.Equal(want) {
		t.Fatalf("watermark %v after a round that read every PR; want %v", got, want)
	}
	os.Remove(filepath.Join(r.d.dir, "edits.fail"))
	r.round(snapOf(again), t0.Add(2*time.Hour), withEdits()...)
}

// A round whose edits read failed AND one of whose full reads failed did not see every edit: the watermark stays.
func TestAPartialRoundKeepsTheWatermark(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	mark := r.mark()
	r.d.put("edits.fail", "")
	// PR 3 probes fine but its full read fails: its second reviews page is gone.
	r.d.put("3.json", prDoc(3, "hi", true))
	clock = func() time.Time { return t0.Add(time.Hour) }
	defer func() { clock = time.Now }()
	if _, errs := read(context.Background(), r.gh, r.w, snapOf(first), &plugin.Reply{}); errs[2] == nil {
		t.Fatal("PR 3 (second reviews page gone) read without an error")
	}
	r.d.calls()
	if got := r.mark(); !got.Equal(mark) {
		t.Fatalf("watermark moved to %v on a round that missed PR 3's edits; want %v", got, mark)
	}
}

// The watermark is the round's start less editSlack, so the next round asks from just before it.
func TestTheEditsWatermarkIsTheRoundStartLessSlack(t *testing.T) {
	r := newProbeRig(t)
	first := r.round(nil, t0, "CALL 1,2,3,4 probe", "CALL 1,2,3,4 full")
	if got, want := r.mark(), t0.Add(-editSlack); !got.Equal(want) {
		t.Fatalf("watermark %v; want %v", got, want)
	}
	r.round(snapOf(first), t0.Add(time.Hour), withEdits()...)
	if got, want := r.mark(), t0.Add(time.Hour-editSlack); !got.Equal(want) {
		t.Fatalf("watermark %v; want %v", got, want)
	}
}

// A critic of fewer than probeFrom PRs never probes and never asks for edits: one full read a round.
func TestASmallCriticReadsInFullWithoutProbing(t *testing.T) {
	d := newPRDir(t)
	for n := 1; n <= 2; n++ {
		d.put(fmt.Sprintf("%d.json", n), prDoc(n, "hi", false))
	}
	gh := forgetest.FakeGH(t, "prs-dir")
	w := &model.Critic{Name: "c2", PRs: refs(1, 2)}
	if _, errs := read(context.Background(), gh, w, nil, &plugin.Reply{}); errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if got := d.calls(); strings.Join(got, "|") != "CALL 1,2 full" {
		t.Fatalf("a 2-PR critic: calls %q; want one full read and no probe", got)
	}
}
