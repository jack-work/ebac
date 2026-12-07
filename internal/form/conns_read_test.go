package form

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// Listing critics reads every candidate form (#100: ls read 380-670) with at
// most ReadConcurrency (8) in flight, and keeps the list's order. The endpoint
// holds each read until a 9th is in flight or 1 s passes, so an unbounded
// lister shows 9 and a sequential one 1.
func TestListingReadsAtMostEightFormsAtOnceInListOrder(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa := figarotest.New(t)
	ids := figarotest.FormIDs(16)
	for _, id := range ids {
		fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: id, Kind: "form", Name: "ebac-" + id[28:]})
	}
	var mu sync.Mutex
	inflight, most := 0, 0
	nine := make(chan struct{})
	var once sync.Once
	fa.OnForm = func(string) {
		mu.Lock()
		inflight++
		if inflight > most {
			most = inflight
		}
		if inflight == 9 {
			once.Do(func() { close(nine) })
		}
		mu.Unlock()
		select {
		case <-nine:
		case <-time.After(time.Second):
		}
		mu.Lock()
		inflight--
		mu.Unlock()
	}
	f := figaro.NewFigaro(fa.Sock)
	f.CallConns = 12 // more connections than the bound: the bound is what limits
	defer f.Close()
	st, err := NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	forms, err := st.criticForms(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	peak := most
	mu.Unlock()
	if peak != 8 {
		t.Fatalf("most form reads in flight: %d; want 8", peak)
	}
	if len(forms) != 16 {
		t.Fatalf("read %d critic forms; want 16", len(forms))
	}
	for i, fm := range forms {
		if fm.ID != ids[i] {
			t.Fatalf("form %d is %s; want %s (list order)", i, fm.ID, ids[i])
		}
	}
}
