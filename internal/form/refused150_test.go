package form

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gluck/ebac/sdk/model"
)

// #150 (b): the form budget follows figaro's segment size: 3/32 of it, so
// figaro's default 2 MiB keeps today's 192 KiB and an 8 MiB segment gives 768 KiB.
func TestBudgetFollowsTheFigaroSegment(t *testing.T) {
	for _, c := range []struct{ seg, want int }{
		{0, 192 * 1024},
		{2 * 1024 * 1024, 192 * 1024},
		{8 * 1024 * 1024, 768 * 1024},
		{-1, 192 * 1024},
	} {
		if got := model.FormStateBudget(c.seg); got != c.want {
			t.Errorf("FormStateBudget(%d) = %d, want %d", c.seg, got, c.want)
		}
	}
	if model.FormStateBudget(0) != FormStateBudget {
		t.Fatalf("the default budget moved: %d, was %d", model.FormStateBudget(0), FormStateBudget)
	}
	var tr model.Trusted
	if err := json.Unmarshal([]byte(`{"forge_hosts":["h"],"figaro_segment_size":8388608}`), &tr); err != nil {
		t.Fatal(err)
	}
	if got := model.FormStateBudget(tr.FigaroSegmentSize); got != 786432 {
		t.Fatalf("config figaro_segment_size 8 MiB gave %d B, want 786432", got)
	}
}

// #150 (c): an over-budget refusal is a typed error the poller can tell from
// figaro failing; a write that shrinks the form always passes.
func TestOverBudgetIsTyped(t *testing.T) {
	err := checkBudget("@f", 100, 300, 200)
	if !errors.Is(err, ErrOverBudget) || !Refused(err) {
		t.Fatalf("refusal not typed: %v", err)
	}
	if !strings.Contains(err.Error(), "300 B, over the 200 B budget") {
		t.Fatalf("message lost its numbers: %v", err)
	}
	if err := checkBudget("@f", 400, 300, 200); err != nil {
		t.Fatalf("a shrinking write was refused: %v", err)
	}
	if Refused(fmt.Errorf("figaro: connection refused")) {
		t.Fatal("a daemon error counted as a refused write")
	}
	if !Refused(fmt.Errorf("write @f refused: %w: rename", ErrCriticGuard)) {
		t.Fatal("a critic-guard refusal not counted")
	}
}

// #150 (d): the refused-state marker: absent = not refused; written by
// MarkStateRefused, cleared by ClearStateRefused; an unreadable marker fails
// closed; NoteAlarmed records the alarm time and a re-mark keeps it (review
// B1: a re-mark that zeroed it woke every round).
func TestStateRefusedMarker(t *testing.T) {
	var warn bytes.Buffer
	s := &Store{Root: t.TempDir(), Warn: &warn}
	const id = "@0000000000000000000000000000c150"
	if _, ok := s.StateRefused(id); ok {
		t.Fatal("no marker read as refused")
	}
	if err := s.MarkStateRefused(id, checkBudget(id, 1, 300, 200), nil); err != nil {
		t.Fatal(err)
	}
	r, ok := s.StateRefused(id)
	if !ok || r.At.IsZero() || !strings.Contains(r.Error, "over the 200 B budget") {
		t.Fatalf("marker %+v ok=%v", r, ok)
	}
	at := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	if err := s.NoteAlarmed(id, at); err != nil {
		t.Fatal(err)
	}
	if r2, _ := s.StateRefused(id); !r2.AlarmedAt.Equal(at) || !r2.At.Equal(r.At) {
		t.Fatalf("alarm time %v (first refusal %v -> %v)", r2.AlarmedAt, r.At, r2.At)
	}
	if err := s.MarkStateRefused(id, checkBudget(id, 1, 400, 200), nil); err != nil {
		t.Fatal(err)
	}
	if r3, _ := s.StateRefused(id); !r3.AlarmedAt.Equal(at) || !r3.At.Equal(r.At) || !strings.Contains(r3.Error, "400 B") {
		t.Fatalf("a re-mark lost the alarm time or the first refusal: %+v", r3)
	}
	s.ClearStateRefused(id)
	if _, ok := s.StateRefused(id); ok {
		t.Fatal("a cleared marker still reads as refused")
	}
	if err := os.MkdirAll(s.Root+"/runtime", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.refusedPath(id), []byte(`{"at":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.StateRefused(id); !ok {
		t.Fatal("an unreadable marker did not fail closed")
	}
}

// #150 (a): the keel-branches state is stripped from every write, read back
// from disk, and overlaid on the runtime (the form's copy only when there is
// no file: the one-time migration).
func TestKeelBranchesStateLivesOnDisk(t *testing.T) {
	set := map[string]json.RawMessage{"system": json.RawMessage(
		`{"ebac":{"runtime":{"round":7,"children":{"a":"@x"},"keel_branches":{"branches":{"w":{"k":"a"}}}}}}`)}
	stripLocal(set)
	if got := string(set["system"]); strings.Contains(got, "keel_branches") || !strings.Contains(got, `"children":{"a":"@x"}`) {
		t.Fatalf("strip: %s", got)
	}
	s := &Store{Root: t.TempDir()}
	const id = "@0000000000000000000000000000c150"
	state := json.RawMessage(`{"branches":{"work/u/t":{"k":"u--t","h":"abc"}},"feed":9}`)
	if err := s.writeKeelLocal(id, state); err != nil {
		t.Fatal(err)
	}
	if got := s.readKeelLocal(id); string(got) != string(state) {
		t.Fatalf("round trip: %s", got)
	}
	keys := map[string]json.RawMessage{"system": json.RawMessage(`{"ebac":{"runtime":{"round":4,"keel_branches":{"feed":1}}}}`)}
	f := &CriticForm{Keys: keys}
	if got := string(f.ebac().Runtime.KeelBranches); got != `{"feed":1}` {
		t.Fatalf("no file: the form's copy is the state: %s", got)
	}
	f.keelLocal = s.readKeelLocal(id)
	e := f.ebac()
	if string(e.Runtime.KeelBranches) != string(state) || e.Runtime.Round != 4 {
		t.Fatalf("overlay: %s round %d", e.Runtime.KeelBranches, e.Runtime.Round)
	}
}

// #150 (a), the live shape: keel-work's 86 followed branches (synthetic
// names, the measured sizes: ~48 paths, ~40 commits, ~260 B of fact digests
// each) are ~176 KB of keel state. Kept on the form it pushes a critic form
// over the 192 KiB budget; stripped, the same form is a few KB.
func TestEightySixBranchesFitOnlyOffTheForm(t *testing.T) {
	branches := map[string]any{}
	for i := 0; i < 86; i++ {
		var paths, commits []string
		for j := 0; j < 48; j++ {
			paths = append(paths, fmt.Sprintf("service/component-%02d/src/module_%03d/file_%03d.rs", i%7, j, i))
		}
		for j := 0; j < 40; j++ {
			commits = append(commits, fmt.Sprintf("%012x", i*1000+j))
		}
		facts := map[string]string{}
		for j := 0; j < 8; j++ {
			facts[fmt.Sprintf("fact%d", j)] = fmt.Sprintf("%016x", i*j+1)
		}
		branches[fmt.Sprintf("work/user-%02d/topic-%03d", i%9, i)] = map[string]any{
			"k": fmt.Sprintf("user-%02d--topic-%03d", i%9, i), "h": fmt.Sprintf("%040x", i), "c": commits, "p": paths, "f": facts}
	}
	kb := model.MustJSON(map[string]any{"branches": branches, "feed": 123456, "feed_started": true, "passes": 999})
	if len(kb) < 150*1024 {
		t.Fatalf("fixture too small to stand for keel-work: %d B", len(kb))
	}
	children := map[string]string{}
	for i := 0; i < 93; i++ {
		children[fmt.Sprintf("user-%02d--topic-%03d", i%9, i)] = fmt.Sprintf("@%032x", i)
	}
	rt := map[string]any{"round": 13857, "children": children, "keel_branches": json.RawMessage(kb)}
	system := model.MustJSON(map[string]any{"ebac": map[string]any{"runtime": rt}})
	board := func(sys json.RawMessage) int {
		return len(model.MustJSON(map[string]json.RawMessage{"system": sys, "critic": json.RawMessage(`{"name":"keel-work"}`)}))
	}
	if n := board(system); n <= FormStateBudget {
		t.Fatalf("control: with the keel state on the form the board is %d B, under %d: the row proves nothing", n, FormStateBudget)
	}
	set := map[string]json.RawMessage{"system": system}
	stripLocal(set)
	if n := board(set["system"]); n > 150*1024 {
		t.Fatalf("the keel state stripped, the form is still %d B (> 150 KB)", n)
	}
}

// #150 review B3: the refusal record fails CLOSED: a marker the disk refuses
// is held in memory (minting stays blocked in this process), and a marker
// whose presence cannot be told (a Stat error other than "does not exist")
// reads as refused.
func TestStateRefusedFailsClosed(t *testing.T) {
	ro := &Store{Root: t.TempDir() + "/file-not-dir", Warn: &bytes.Buffer{}}
	if err := os.WriteFile(ro.Root, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	const id = "@0000000000000000000000000000c150"
	if err := ro.MarkStateRefused(id, checkBudget(id, 1, 300, 200), nil); err == nil {
		t.Fatal("control: the marker under a file was written, the row proves nothing")
	}
	if _, ok := ro.StateRefused(id); !ok {
		t.Fatal("a refusal whose marker could not be written read as not refused (fails open)")
	}
	ro.ClearStateRefused(id)

	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only directory: the halves below need a non-root worker")
	}
	// A marker the disk refuses where the file plainly does not exist (a
	// read-only runtime directory: Stat says ENOENT): only the memory hold
	// keeps the refusal.
	rw := &Store{Root: t.TempDir(), Warn: &bytes.Buffer{}}
	if err := os.MkdirAll(rw.Root+"/runtime", 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rw.Root+"/runtime", 0o755) })
	if err := rw.MarkStateRefused(id, checkBudget(id, 1, 300, 200), nil); err == nil {
		t.Fatal("control: the marker in a read-only directory was written, the row proves nothing")
	}
	if _, err := os.Stat(rw.refusedPath(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control: the marker's Stat is %v, want does-not-exist", err)
	}
	if _, ok := rw.StateRefused(id); !ok {
		t.Fatal("a refusal the disk would not record read as not refused (the memory hold is gone: fails open)")
	}

	s := &Store{Root: t.TempDir(), Warn: &bytes.Buffer{}}
	dir := s.Root + "/runtime"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, ok := s.StateRefused(id); !ok {
		t.Fatal("a marker whose presence cannot be told (EACCES) read as not refused (fails open)")
	}
}

// #150 review B1: only a save made AFTER the round's child forms ends a
// refusal. A refused save records it; the round's pre-mint save
// (SaveRoundBeforeForms) landing keeps it (the children it is about to mint
// are not in what it saved); the post-mint save (SaveRound) landing ends it.
// At d2e49ea the pre-mint save cleared it and every round re-minted.
func TestOnlyThePostMintSaveEndsARefusal(t *testing.T) {
	refuse := true
	var saves int
	s := &Store{Root: t.TempDir(), Warn: &bytes.Buffer{}}
	s.CommitFn = func(_ context.Context, id string, build func(map[string]json.RawMessage, EbacState) (map[string]json.RawMessage, []string)) error {
		saves++
		build(map[string]json.RawMessage{}, EbacState{})
		if refuse {
			return fmt.Errorf("write %s refused: %w: form state would be 300 B, over the 200 B budget", id, ErrOverBudget)
		}
		return nil
	}
	w := &model.Critic{Name: "keel-work", FormID: "@0000000000000000000000000000c150", Source: model.SourceKeelBranches,
		EverySec: 120, CreatedAt: time.Unix(0, 0).UTC(), Branches: &model.KeelBranches{Repo: "acme/widgets"}}
	ctx := context.Background()
	if err := s.SaveRound(ctx, w, nil, nil, nil); !Refused(err) {
		t.Fatalf("control: the refused save returned %v", err)
	}
	if _, ok := s.StateRefused(w.FormID); !ok {
		t.Fatal("a refused own save left no refusal")
	}
	refuse = false
	if err := s.SaveRoundBeforeForms(ctx, w, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.StateRefused(w.FormID); !ok {
		t.Fatal("the round's PRE-mint save ended the refusal: the children it then mints are lost again (re-mint every round)")
	}
	if err := s.SaveRound(ctx, w, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.StateRefused(w.FormID); ok {
		t.Fatal("the post-mint save landed and the refusal stands (minting never resumes)")
	}
	if saves != 3 {
		t.Fatalf("%d saves reached the commit, want 3", saves)
	}
}
