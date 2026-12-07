package fleet

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
	"github.com/jack-work/ebac/internal/form"
)

// LIVE-SHAPED fixtures (#156). testdata/shape-*.json are records copied from
// the fleet's figaro daemon on 2026-12-04 (`figaro ls -j`: the rows of the
// three ebac singletons; `figaro state <queue> -j`: the queue form) with only
// their ids, handles, timestamps and repository names replaced by synthetic
// values of the same shape: every field, every value type, the queue's 8-hex
// short id (not the 32-hex ids the other tests use) and its three done items
// are as the daemon gave them. The VERBATIM records live on the private side:
// the fleet runs this same test over them by setting EBAC_LIVE_FIXTURES to a
// directory holding singleton-rows.json and queue-form.json.
//
//go:embed testdata/shape-singleton-rows.json
var shapeSingletonRows []byte

//go:embed testdata/shape-queue-form.json
var shapeQueueForm []byte

// liveRecords: the private verbatim copy when EBAC_LIVE_FIXTURES names one
// (both files must be there), else the embedded shape copy.
func liveRecords(t *testing.T) (rows, queueForm []byte, source string) {
	t.Helper()
	dir := os.Getenv("EBAC_LIVE_FIXTURES")
	if dir == "" {
		return shapeSingletonRows, shapeQueueForm, "embedded shape copy"
	}
	var err error
	if rows, err = os.ReadFile(filepath.Join(dir, "singleton-rows.json")); err != nil {
		t.Fatal(err)
	}
	if queueForm, err = os.ReadFile(filepath.Join(dir, "queue-form.json")); err != nil {
		t.Fatal(err)
	}
	return rows, queueForm, dir
}

// #156 on the live records: FindForms picks the queue row by its name and
// confirms it by the form's kind, reading that form only; the other
// singletons and the filler critic forms are never read; an idle promote of
// the queue (every item done) skips the census.
func TestFindFormsAndPromoteOnLiveRecords(t *testing.T) {
	rowsJSON, queueJSON, source := liveRecords(t)
	t.Logf("records: %s", source)
	var live []rpc.FigaroInfoResponse
	if err := json.Unmarshal(rowsJSON, &live); err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, r := range live {
		names[r.Name] = r.ID
	}
	if len(live) != 3 || len(names) != 3 || names["ebac-queue"] == "" || names["ebac-roster"] == "" || names["ebac-ebacd"] == "" {
		t.Fatalf("live rows %d (%v); want exactly ebac-queue, ebac-roster, ebac-ebacd", len(live), names)
	}
	queue := names["ebac-queue"]
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(queueJSON, &keys); err != nil {
		t.Fatal(err)
	}
	items := 0
	for k := range keys {
		if strings.HasPrefix(k, "q_") {
			items++
		}
	}
	if items == 0 {
		t.Fatal("the queue form holds no items: not the incident's shape")
	}
	if os.Getenv("EBAC_LIVE_FIXTURES") == "" && items != 3 {
		t.Fatalf("the shape copy holds %d items; the live queue held 3", items)
	}

	fa := figarotest.New(t)
	fa.Rows = append(fa.Rows, live...)
	var others []string
	for i, id := range figarotest.FormIDs(20) {
		fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: "@" + id, Kind: "form", Name: fmt.Sprintf("ebac-c%d", i)})
		others = append(others, "@"+id)
	}
	for _, r := range live {
		if r.ID != queue {
			others = append(others, r.ID)
		}
	}
	fa.Forms = map[string]string{queue: string(queueJSON)}

	t.Setenv("EBAC_STATE", t.TempDir())
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	found, err := FindForms(context.Background(), f, QueueFormName, "ebac.queue")
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0] != queue {
		t.Fatalf("found %v; want [%s]", found, queue)
	}
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	p := &Promoter{Store: st, Fig: f, FormID: found[0], Out: &out}
	if _, err := p.Promote(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("queue: idle: %d item(s), none pending or promoted: critic census skipped\n", items); out.String() != want {
		t.Fatalf("out %q; want %q", out.String(), want)
	}
	if n := fa.Reads(queue); n != 2 {
		t.Errorf("reads of the queue: %d; want 2 (find, then read its items)", n)
	}
	for _, id := range others {
		if n := fa.Reads(id); n != 0 {
			t.Errorf("read %s %d time(s); want 0", id, n)
		}
	}
}
