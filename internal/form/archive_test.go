package form

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jack-work/ebac/internal/livetest"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/figaro/api/rpc"
)

// An archived critic's form is renamed out of enumeration, keeps kind, and the archive patch NEVER names target-aria:
// figaro 0.77 refuses a write to it from anyone but the role's owner, and the refusal failed the whole patch (rm
// --purge, 11-19). RED if retireKeys removes target-aria again, or stops renaming.
func TestRetireKeysRenamesAndNeverTouchesTheSeat(t *testing.T) {
	cur := map[string]json.RawMessage{"name": model.MustJSON("ebac-x"), "target-aria": model.MustJSON("abc"), "kind": model.MustJSON(criticKind)}
	w := &model.Critic{Name: "x"}

	// Control: a live critic keeps its name.
	set := map[string]json.RawMessage{}
	if rm := retireKeys(w, cur, set); rm != nil || set["name"] != nil {
		t.Fatalf("live critic retired: remove=%v set=%v", rm, set)
	}

	w.Runtime.Archived = true
	set = map[string]json.RawMessage{"kind": model.MustJSON(criticKind)}
	rm := retireKeys(w, cur, set)
	if string(set["name"]) != `"ebac-archived-x"` {
		t.Fatalf("name = %s", set["name"])
	}
	if rm != nil {
		t.Fatalf("remove = %v; the archive patch must not touch target-aria", rm)
	}
	if _, touched := set["target-aria"]; touched || set["kind"] == nil {
		t.Fatalf("set %v: target-aria must be absent, kind kept", set)
	}
}

func TestCriticRowsSkipsArchivedFromTheRowAlone(t *testing.T) {
	rows := []rpc.FigaroInfoResponse{
		{ID: "live", Kind: "form", Name: "ebac-x"},
		{ID: "arch", Kind: "form", Name: "ebac-archived-x"},
		{ID: "aria", Kind: "aria", Name: "ebac-y"},
		{ID: "other", Kind: "form", Name: "notes"},
	}
	got := rowIDs(candidateRows(rows))
	if got != "live" {
		t.Fatalf("rows read = %q; want only live", got)
	}
	// Negative control: the same retired form under its pre-archive name is
	// read, so the name is the only thing keeping it out.
	rows[1].Name = "ebac-x-old"
	if got := rowIDs(candidateRows(rows)); got != "live,arch" {
		t.Fatalf("unrenamed archived form: rows read = %q; want live,arch", got)
	}
}

func rowIDs(rows []rpc.FigaroInfoResponse) string {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return strings.Join(ids, ",")
}

func TestValidNameRefusesTheArchivedPrefix(t *testing.T) {
	if err := model.ValidName("archived-x"); err == nil {
		t.Fatal("archived-x accepted: its form would be invisible to enumeration")
	}
	if err := model.ValidName("archivist"); err != nil {
		t.Fatalf("control: %v", err)
	}
}

// Live: an archived form is renamed, seatless, and never read again by the
// enumeration; the same probe sees the read while the form is live.
func TestLiveArchivedFormIsNotRead(t *testing.T) {
	f := liveOrSkip(t)
	ctx := context.Background()
	name := fmt.Sprintf("livetest-arch-%d", time.Now().UnixNano()%1e9)
	id, err := f.FormNew(ctx, "ebac-"+name)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	livetest.Remove(t, f, id)
	st := &Store{Root: t.TempDir(), Fig: f, formOf: map[string]string{}}
	w := &model.Critic{Name: name, FormID: id}
	if err := st.SaveCriticRecordingForTest(ctx, w); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := f.SetJSON(ctx, id, "target-aria", "0000livetest0000"); err != nil {
		t.Fatalf("set target-aria: %v", err)
	}

	enumerate := func() (string, bool) {
		var buf bytes.Buffer
		undo := figaro.AuditTo(&buf)
		defer undo()
		fresh := figaro.NewFigaro("") // dialled after AuditTo, so tapped
		defer fresh.Close()
		s := &Store{Root: st.Root, Fig: fresh, formOf: map[string]string{}}
		forms, err := s.criticForms(ctx)
		if err != nil {
			t.Fatalf("enumerate: %v", err)
		}
		found := false
		for _, cf := range forms {
			found = found || cf.ID == id
		}
		return buf.String(), found
	}
	if audit, found := enumerate(); !found || !strings.Contains(audit, id) {
		t.Fatalf("control: the live form was not read (found=%v):\n%s", found, audit)
	}

	w.Runtime.Archived = true
	if err := st.SaveCriticRecordingForTest(ctx, w); err != nil {
		t.Fatalf("archive: %v", err)
	}
	keys, err := f.Form(ctx, id)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if keys["name"] != model.ArchivedFormPrefix+name || keys["target-aria"] != "0000livetest0000" || keys["kind"] != criticKind {
		t.Fatalf("archived form: name=%v target-aria=%v kind=%v", keys["name"], keys["target-aria"], keys["kind"])
	}
	if audit, found := enumerate(); found || strings.Contains(audit, id) {
		t.Fatalf("the archived form was read (found=%v):\n%s", found, audit)
	}
}

// The GitHub cache's register answers in sync (sync.praxis_new.<id>): a save
// must keep it there, and still retire the legacy sync key elsewhere.
func TestSyncIsKeptOnlyOnTheGitHubCacheRegister(t *testing.T) {
	if retiredKey(&model.Critic{Source: model.SourceGHCache}, "sync") {
		t.Fatal("the GitHub cache's sync key was retired on save")
	}
	for _, src := range []string{"", "github-pr", "teams-chat", model.SourceKeelBranches} {
		if !retiredKey(&model.Critic{Source: src}, "sync") {
			t.Errorf("source %q: the legacy sync key survived the save", src)
		}
	}
	for _, k := range []string{"delta", "succession", "succession_state"} {
		if !retiredKey(&model.Critic{Source: model.SourceGHCache}, k) {
			t.Errorf("%s survived on the GitHub cache", k)
		}
	}
}
