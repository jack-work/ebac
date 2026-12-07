package main

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
	"github.com/jack-work/ebac/internal/form"
)

// twinCritics is a fake figaro with critic c1 claimed by two forms and critic
// c2 by one.
func twinCritics(t *testing.T) (*figarotest.Angelus, []string) {
	ids := figarotest.FormIDs(3)
	fa := figarotest.New(t)
	fa.Rows = []rpc.FigaroInfoResponse{
		{ID: ids[0], Kind: "form", Name: "ebac-c1"},
		{ID: ids[1], Kind: "form", Name: "ebac-c1"},
		{ID: ids[2], Kind: "form", Name: "ebac-c2"},
	}
	fa.Forms = map[string]string{
		ids[0]: `{"kind":"ebac.critic","name":"ebac-c1","critic":{"name":"c1"}}`,
		ids[1]: `{"kind":"ebac.critic","name":"ebac-c1","critic":{"name":"c1"}}`,
		ids[2]: `{"kind":"ebac.critic","name":"ebac-c2","critic":{"name":"c2"}}`,
	}
	return fa, ids
}

// #156b review B1: `ebac show --live` lists figaro even when a locator would
// answer (the escape hatch the non-live errors name).
func TestShowLiveNeverAsksTheRoster(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa, ids := twinCritics(t)
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	st.Locate = func(context.Context, string) (string, error) { asked++; return ids[2], nil }
	got, err := showForm(context.Background(), st, "c2", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != ids[2] {
		t.Fatalf("form %s; want %s", got.ID, ids[2])
	}
	if asked != 0 || fa.Calls(rpc.MethodList) != 1 {
		t.Fatalf("--live asked the locator %d time(s) and listed figaro %d time(s); want 0 and 1", asked, fa.Calls(rpc.MethodList))
	}
}
