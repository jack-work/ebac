package main

import (
	"context"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// #100 acceptance (wick-cymbal 12-01): ONE run of `ebac ls` or `ebac show`
// opens at most two connections to figaro, however many critic forms there
// are (seats and timers run both every few minutes; on 12-01 each ls held
// 380-670 at once). 30 critic forms: the old client dialled one per form.
func TestOneLsOrShowRunOpensAtMostTwoConnections(t *testing.T) {
	ids := figarotest.FormIDs(30)
	for _, c := range []struct {
		verb string
		run  func(context.Context, globals, []string) error
		args []string
	}{
		{"ls", cmdLs, []string{"-j", "--live"}},
		{"show", cmdShow, []string{"--live", "--critic", ids[17]}},
	} {
		t.Run(c.verb, func(t *testing.T) {
			t.Setenv("EBAC_STATE", t.TempDir()) // #102: --live, the paths that still talk to figaro
			fa := figarotest.New(t)
			for _, id := range ids {
				fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: id, Kind: "form", Name: "ebac-" + id[28:]})
			}
			if err := c.run(context.Background(), globals{figaro: fa.Sock}, c.args); err != nil {
				t.Fatalf("ebac %s: %v", c.verb, err)
			}
			if n := fa.Dialled(); n != 2 {
				t.Fatalf("one ebac %s run over %d critic forms dialled %d connections; want 2 (angelus + one call connection)", c.verb, len(ids), n)
			}
		})
	}
}
