package model

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"
)

// liveShapedRefs are refs in the exact shape the live critics and queue carry (a GHE pull URL, an
// owner/repo#n slug), with the host, owner and repo renamed (this repository is public) but the
// character classes and lengths kept: lowercase owner of 3, lowercase repo of 6, invented PR numbers of the live lengths.
var liveShapedRefs = []struct {
	in, owner, repo string
	n               int
}{
	{"https://ghe.example/abc/widget/pull/512340", "abc", "widget", 512340},
	{"https://ghe.example/abc/widget/pull/512377", "abc", "widget", 512377},
	{"abc/widget#509812", "abc", "widget", 509812},
	{"abc/widget#31402", "abc", "widget", 31402},
	{"abc/widget#31455", "abc", "widget", 31455},
	{"abc/widget#31459", "abc", "widget", 31459},
	{"https://github.com/Some-User_x/widget.js/pull/7", "Some-User_x", "widget.js", 7},
}

func checkAccepted(t *testing.T, in, owner, repo string, n int) {
	t.Helper()
	r, err := ParsePRRef(in)
	if err != nil {
		t.Errorf("ParsePRRef(%q): %v (a live ref must be accepted)", in, err)
		return
	}
	if (owner != "" && (r.Owner != owner || r.Repo != repo)) || (n != 0 && r.Number != n) {
		t.Errorf("ParsePRRef(%q) = %s/%s#%d, want %s/%s#%d", in, r.Owner, r.Repo, r.Number, owner, repo, n)
	}
	if k := PrFormKey(r.Key()); strings.Contains(k, ".") || k != strings.ReplaceAll(string(MakePRKey(r.Owner, r.Repo, r.Number)), ".", "%2E") {
		t.Errorf("PrFormKey(%q) = %q", in, k)
	}
}

// TestParsePRRefAcceptsLiveRefs: the forge-name check refuses nothing a live critic or queue holds.
// LIVE_PRS names an optional file of verbatim live refs (one per line, "ref" or "ref owner repo n"),
// read by the proof run and kept out of this public repository.
func TestParsePRRefAcceptsLiveRefs(t *testing.T) {
	for _, c := range liveShapedRefs {
		checkAccepted(t, c.in, c.owner, c.repo, c.n)
	}
	p := os.Getenv("LIVE_PRS")
	if p == "" {
		return
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatalf("LIVE_PRS: %v", err)
	}
	defer f.Close()
	rows := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) == 0 || strings.HasPrefix(fs[0], "#") {
			continue
		}
		rows++
		if len(fs) == 4 {
			n, _ := strconv.Atoi(fs[3])
			checkAccepted(t, fs[0], fs[1], fs[2], n)
		} else {
			checkAccepted(t, fs[0], "", "", 0)
		}
	}
	t.Logf("LIVE_PRS: %d verbatim live refs checked", rows)
	if rows == 0 {
		t.Fatalf("LIVE_PRS %s holds no refs", p)
	}
}
