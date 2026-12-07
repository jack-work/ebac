package main

import (
	"context"
	"testing"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
)

// #156b review B3: ebacd's endpoint never names a critic two forms claim, so a
// verb falls back to the census, which refuses naming both, instead of acting
// on the claimant the scheduler kept.
func TestTheRosterEndpointLeavesOutATwiceClaimedCritic(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa, ids := twinCritics(t)
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	st, err := form.NewStore(f)
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.Census(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	forms := rosterForms(c, st.CriticsOf(c))
	if id, ok := forms["c1"]; ok {
		t.Fatalf("endpoint names %s for c1, which two forms claim; want no answer", id)
	}
	if forms["c2"] != ids[2] {
		t.Fatalf("endpoint names %q for c2; want %s", forms["c2"], ids[2])
	}
}
