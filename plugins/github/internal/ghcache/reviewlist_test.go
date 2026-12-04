package ghcache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The deep read's reviews become the form's review list, every one by
// GitHub's id (COMMENTED included; one with no id is skipped: nothing could
// name it), each body cut to ReviewHead with the WHOLE body's digest, and
// the reader's own pending reviews become the form's pending. RED if a
// COMMENTED review, an id, the cut or the whole-body digest is lost, or a
// pending review is.
func TestTheDeepReadListsEveryReviewAndOurPending(t *testing.T) {
	pr := synthPR(t, 4101, "our-author", nil, false, 0)
	long := strings.Repeat("abcdefghij", 20)
	pr.Reviews.Nodes = []Review{
		{ID: "PRR_r1", Author: &Login{Login: "Bob"}, State: "COMMENTED", SubmittedAt: "2026-11-20T01:00:00Z", Body: ""},
		{ID: "PRR_r2", Author: &Login{Login: "carol"}, State: "APPROVED", SubmittedAt: "2026-11-20T02:00:00Z", Body: long},
		{ID: "", Author: &Login{Login: "dave"}, State: "COMMENTED", SubmittedAt: "2026-11-20T03:00:00Z", Body: "no id"},
	}
	pr.Pending.Nodes = []PendingNode{{ID: "PRR_p1", DatabaseID: 901, CreatedAt: "2026-11-20T04:00:00Z", Author: &Login{Login: "Me"}}}
	pr.Pending.Nodes[0].Comments.TotalCount = 2
	g := GHOf(pr)
	want := map[string]SeenReview{
		"PRR_r1": {Login: "bob", State: "COMMENTED", At: "2026-11-20T01:00:00Z", Body: "", Digest: "e3b0c44298fc1c14"},
		"PRR_r2": {Login: "carol", State: "APPROVED", At: "2026-11-20T02:00:00Z", Body: long[:120], Cut: true, Digest: "5d21f71a6600f375"},
	}
	if g.ReviewList == nil || !reflect.DeepEqual(*g.ReviewList, want) {
		t.Fatalf("review list %+v\nwant %+v", g.ReviewList, want)
	}
	wantP := []Pending{{ID: "PRR_p1", DatabaseID: 901, Author: "me", CreatedAt: "2026-11-20T04:00:00Z", Comments: 2}}
	if g.Pending == nil || !reflect.DeepEqual(*g.Pending, wantP) {
		t.Fatalf("pending %+v, want %+v", g.Pending, wantP)
	}

	// None of either: the form says so ({} and []), so a reader can tell "none" from "never read".
	pr.Reviews.Nodes, pr.Pending.Nodes = nil, nil
	b, _ := json.Marshal(GHOf(pr))
	for _, k := range []string{`"review_list":{}`, `"pending":[]`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("gh %s lacks %s", b, k)
		}
	}
}

// A review list that alone passes MaxForm loses its bodies first, then is
// dropped whole (each named in the sync's trimmed), before the per-login
// verdicts, which merge rules and a view fall back to. RED if the verdicts go
// first, the bodies are not cut first, or the list is kept over the cap.
func TestTheFormTrimDropsTheReviewListBeforeTheVerdicts(t *testing.T) {
	pr := synthPR(t, 4102, "our-author", nil, false, 0)
	for i := 0; i < 30; i++ {
		pr.Reviews.Nodes = append(pr.Reviews.Nodes, Review{ID: fmt.Sprintf("PRR_%0300d", i), Author: &Login{Login: "rev"},
			State: "APPROVED", SubmittedAt: fmt.Sprintf("2026-11-20T01:%02d:00Z", i), Body: strings.Repeat("x", 200)})
	}
	g := GHOf(pr)
	fw, _, _ := entityWrite("widget-pr-4102", pr, g, nil, &Entity{Repo: "acme/widget", N: 4102}, t0, "", testRV, nil)
	var got GH
	if err := json.Unmarshal(fw.Set["gh"], &got); err != nil {
		t.Fatal(err)
	}
	var sy SyncKey
	if err := json.Unmarshal(fw.Set["sync"], &sy); err != nil {
		t.Fatal(err)
	}
	if got.ReviewList != nil || !slices.Contains(sy.Trimmed, "review_list") {
		t.Fatalf("review list kept (%v) or not named (trimmed %v)", got.ReviewList != nil, sy.Trimmed)
	}
	if b, l := slices.Index(sy.Trimmed, "review_list.bodies"), slices.Index(sy.Trimmed, "review_list"); b < 0 || b > l {
		t.Fatalf("trimmed %v: the review bodies must go before the list", sy.Trimmed)
	}
	if r, ok := got.Reviews["rev"]; !ok || r.State != "APPROVED" || slices.Contains(sy.Trimmed, "reviews") {
		t.Fatalf("the per-login verdicts were cut: %+v (trimmed %v)", got.Reviews, sy.Trimmed)
	}
	if n := len(fw.Set["gh"]) + len(fw.Set["parsed"]) + len(fw.Set["sync"]); n > MaxForm {
		t.Fatalf("form %d bytes, over %d", n, MaxForm)
	}
}

// liveDeep is what a live deep read must give: every review id on the list,
// how many pending reviews, and each login's verdict id.
type liveDeep struct {
	Ref        string            `json:"ref"`
	ReviewIDs  []string          `json:"review_ids"`
	Pending    int               `json:"pending"`
	VerdictIDs map[string]string `json:"verdict_ids"`
}

// The deep read's decoder and GHOf on live-shaped GraphQL answers:
// testdata/deep-live-shaped holds shape-verbatim fakes of live deep-read
// responses (keys, nesting, types, counts and lengths as answered; names,
// ids and prose replaced; SOURCE.txt says so). EBAC_GHCACHE_LIVE points the
// same test at VERBATIM responses kept outside this public repository (a
// private fleet check runs it there). RED if a review id, a verdict id or the
// pending list is lost in decoding.
func TestTheDeepReadOnLiveRecords(t *testing.T) {
	dir := os.Getenv("EBAC_GHCACHE_LIVE")
	if dir == "" {
		dir = filepath.Join("testdata", "deep-live-shaped")
	}
	t.Logf("records: %s", dir)
	raw, err := os.ReadFile(filepath.Join(dir, "expect-deep.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "SOURCE.txt")); err != nil {
		t.Fatalf("live records without their source: %v", err)
	}
	var expect map[string]liveDeep
	if err := json.Unmarshal(raw, &expect); err != nil {
		t.Fatal(err)
	}
	if len(expect) == 0 {
		t.Fatal("expect-deep.json names no record")
	}
	for name, e := range expect {
		b, err := os.ReadFile(filepath.Join(dir, name+".deep.json"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var resp struct {
			Data struct {
				Repository struct {
					PullRequest *PR `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := json.Unmarshal(b, &resp); err != nil || resp.Data.Repository.PullRequest == nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		g := GHOf(resp.Data.Repository.PullRequest)
		if g.ReviewList == nil || g.Pending == nil {
			t.Fatalf("%s: review list %v, pending %v: want both read", name, g.ReviewList != nil, g.Pending != nil)
		}
		var ids []string
		for id := range *g.ReviewList {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		got := map[string]string{}
		for who, r := range g.Reviews {
			got[who] = r.ID
		}
		if !slices.Equal(ids, e.ReviewIDs) || len(*g.Pending) != e.Pending || !reflect.DeepEqual(got, e.VerdictIDs) {
			t.Errorf("%s: review ids %v, pending %d, verdict ids %v\nwant %v, %d, %v", name, ids, len(*g.Pending), got, e.ReviewIDs, e.Pending, e.VerdictIDs)
		}
	}
}
