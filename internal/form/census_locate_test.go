package form

import (
	"context"
	"errors"
	"testing"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// #156b: with a locator (ebacd's roster endpoint), FindCritic reads ONE form and
// never lists figaro; a locator that is down, names nothing, or names a form
// that now carries another critic falls back to the census.
func TestFindCriticAsksTheLocatorFirst(t *testing.T) {
	t.Setenv("EBAC_STATE", t.TempDir())
	fa, id, orphans := orphanEndpoint(t, 10, 100)
	// #156b review B2: an archived form of c1 that a stale roster still names
	// (archived flag, and a form renamed ebac-archived-*): no answer.
	arch := figarotest.FormIDs(1005)[1003:] // past orphanEndpoint(10, 100)'s 1003 ids
	fa.Forms[arch[0]] = `{"kind":"ebac.critic","name":"ebac-c1","critic":{"name":"c1"},"system":{"ebac":{"runtime":{"archived":true}}}}`
	fa.Forms[arch[1]] = `{"kind":"ebac.critic","name":"ebac-archived-c1","critic":{"name":"c1"}}`
	f := figaro.NewFigaro(fa.Sock)
	defer f.Close()
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		locate func(context.Context, string) (string, error)
		lists  int
	}{
		{"endpoint names the form", func(context.Context, string) (string, error) { return id["c1"], nil }, 0},
		{"endpoint down", func(context.Context, string) (string, error) { return "", errors.New("no roster endpoint") }, 1},
		{"endpoint names nothing", func(context.Context, string) (string, error) { return "", nil }, 1},
		{"endpoint names another critic's form", func(context.Context, string) (string, error) { return id["c2"], nil }, 1},
		{"endpoint names an archived form (flag)", func(context.Context, string) (string, error) { return arch[0], nil }, 1},
		{"endpoint names an archived form (name)", func(context.Context, string) (string, error) { return arch[1], nil }, 1},
	} {
		st, err := NewStore(f)
		if err != nil {
			t.Fatal(err)
		}
		st.Locate = tc.locate
		before, beforeOrphans := fa.Calls(rpc.MethodList), orphanReads(fa, orphans)
		got, err := st.FindCritic(ctx, "c1")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.ID != id["c1"] {
			t.Fatalf("%s: form %s; want c1's %s", tc.name, got.ID, id["c1"])
		}
		if n := fa.Calls(rpc.MethodList) - before; n != tc.lists {
			t.Fatalf("%s: figaro lists %d; want %d", tc.name, n, tc.lists)
		}
		if tc.lists == 0 && orphanReads(fa, orphans) != beforeOrphans {
			t.Fatalf("%s: read orphans on the endpoint path", tc.name)
		}
	}
}
