package ghcache

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The whole-path title takes each piece's n from the issue 0 it sits under (live 12-04: a piece
// split before the split rule moved to issue 0s carries its children's count as its own n, and
// the first whole-path round rendered piece 3 of 7 as [3-11] in every child's title and its own).
// Shape of the live tree, values invented: root [0-7]; piece 3 (own n 11, 11 children) with
// child [1-11]; piece 2 (own n 15) with piece [4-15] (2 children) with leaf [2-2].

func pxn(k, n, parent int, status string, kids int) json.RawMessage {
	m := map[string]any{"topic": "T", "k": k, "n": n, "parent": parent, "summary": "s" + strconv.Itoa(k), "delivers": "D", "status": status}
	if kids > 0 {
		var cs []map[string]any
		for i := 1; i <= kids; i++ {
			cs = append(cs, map[string]any{"number": 9000 + i, "k": i})
		}
		m["children"] = cs
	}
	b, _ := json.Marshal(m)
	return b
}

func TestWholePathTakesEachPiecesNFromItsIssueZero(t *testing.T) {
	forms := map[int]json.RawMessage{
		100: pxn(0, 7, 0, "split", 7),
		103: pxn(3, 11, 100, "claimed", 0), // own n = its children's count (a pre-rule split)
		110: pxn(1, 11, 103, "split", 2),
		102: pxn(2, 15, 100, "claimed", 0),
		120: pxn(4, 15, 102, "split", 2),
		121: pxn(2, 2, 120, "pr-open", 0),
	}
	get := func(n int) (json.RawMessage, bool) { r, ok := forms[n]; return r, ok }
	want := map[int]string{
		103: "[T][3-7] s3",
		110: "[T][3-7][1-11] s1",
		102: "[T][2-7] s2",
		120: "[T][2-7][4-15] s4",
		121: "[T][2-7][4-15][2-2] s2",
	}
	for n, w := range want {
		r, err := renderPraxisAt(forms[n], n, get)
		if err != nil {
			t.Fatalf("#%d: %v", n, err)
		}
		if r.Title != w {
			t.Errorf("#%d: title %q, want %q", n, r.Title, w)
		}
	}
	r, _ := renderPraxisAt(forms[103], 103, get)
	if !strings.Contains(r.Body, "Stack: 3 of 7") {
		t.Errorf("#103 body must say 'Stack: 3 of 7': %q", r.Body)
	}
}

// TestWholePathOnLiveRecords runs the same rule on verbatim praxis forms of a private repository
// (EBAC_TITLE_LIVE_DIR: <n>.praxis.json per issue + want.tsv '<n>\t<title prefix>'); kept out of
// this public tree.
func TestWholePathOnLiveRecords(t *testing.T) {
	dir := os.Getenv("EBAC_TITLE_LIVE_DIR")
	if dir == "" {
		t.Skip("EBAC_TITLE_LIVE_DIR unset: the verbatim records live in the private fleet")
	}
	forms := map[int]json.RawMessage{}
	paths, _ := filepath.Glob(filepath.Join(dir, "*.praxis.json"))
	for _, p := range paths {
		n, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".praxis.json"))
		if err != nil {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		forms[n] = b
	}
	wantB, err := os.ReadFile(filepath.Join(dir, "want.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	get := func(n int) (json.RawMessage, bool) { r, ok := forms[n]; return r, ok }
	rows := 0
	for _, line := range strings.Split(strings.TrimSpace(string(wantB)), "\n") {
		f := strings.SplitN(line, "\t", 2)
		n, _ := strconv.Atoi(f[0])
		r, err := renderPraxisAt(forms[n], n, get)
		if err != nil {
			t.Fatalf("#%d: %v", n, err)
		}
		if !strings.HasPrefix(r.Title, f[1]+" ") {
			t.Errorf("#%d: title %q, want prefix %q", n, r.Title, f[1])
		}
		rows++
	}
	if rows == 0 {
		t.Fatal("want.tsv has no rows")
	}
	t.Logf("LIVE_OK %d rows", rows)
}

func TestRenderEpochIsBumpedForPositionN(t *testing.T) {
	if RenderEpoch < 4 {
		t.Fatalf("RenderEpoch = %d: the corrected piece n must re-judge every praxis issue once (want >= 4)", RenderEpoch)
	}
}
