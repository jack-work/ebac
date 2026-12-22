package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/figclient"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
)

// ProbeDir is the scratch daemon's runtime directory, a sibling of the live daemon's: the probe dials
// <dir of the live socket's dir>/ProbeDir/angelus.sock and nothing else. The operator starts a scratch daemon of a new
// figaro build there (its own state, the live daemon's authz config) and runs the probe as ebac's own user, so a build
// is checked against ebac's real principal before the live daemon moves to it. The socket is fixed, never a caller
// flag: a caller who can run ebac must not choose which socket ebac dials.
const ProbeDir = "figaro-probe"

// probeSocket is the one socket `ebac probe` dials, derived from the live socket (FIGARO_SOCKET, else the local
// default). Never the live socket itself.
func probeSocket() (string, error) {
	live := figclient.LocalSocket()
	s := filepath.Join(filepath.Dir(filepath.Dir(live)), ProbeDir, "angelus.sock")
	if s == live {
		return "", fmt.Errorf("probe socket %s is the live socket", s)
	}
	return s, nil
}

// cmdProbe is `ebac probe [--live] [--write] [--follow ID[,ID...]]`: ebac's own write path (Store.Commit: the nested
// patch figaro's Diff makes) and follow path (figaro.follow), against the scratch daemon at probeSocket, one line per
// step. --live follows on the live daemon instead (a grant on a live form, e.g. a role form only the live store holds);
// it never writes there.
// --write mints a form, writes a member whose name holds a dot under system.ebac.runtime (the shape gh-cache's
// entity alarms take, e.g. alarms["cache-lost.cache"]) and a cache.mark, and reads both back. --follow follows each
// form. Exit status 1 when a step fails.
func cmdProbe(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	write := fs.Bool("write", false, "mint a form and write ebac's runtime shapes to it")
	live := fs.Bool("live", false, "follow on the live daemon (read-only; --write is refused with it)")
	raw := fs.Bool("raw", false, "with --write, also write the dotted member UNESCAPED (the shape figaro >= 0.103.2 refuses): a control")
	follow := fs.String("follow", "", "forms to follow, comma-separated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*write && *follow == "" {
		return fmt.Errorf("usage: ebac probe [--live] [--write [--raw]] [--follow ID[,ID...]]")
	}
	if *live && *write {
		return fmt.Errorf("ebac probe --live only follows: --write never touches the live daemon")
	}
	sock, err := probeSocket()
	if err != nil {
		return err
	}
	if *live {
		sock = figclient.LocalSocket()
	} else if sameSocket(sock, figclient.LocalSocket()) {
		return fmt.Errorf("probe socket %s resolves to the live socket %s", sock, figclient.LocalSocket())
	}
	if g.figaro != "" && g.figaro != sock {
		return fmt.Errorf("ebac probe dials only %s, not --socket %s", sock, g.figaro)
	}
	fmt.Printf("probe: %s\n", sock)
	fig := figaro.NewFigaro(sock)
	failed := 0
	if *write {
		if id, err := probeWrite(ctx, fig, *raw); err != nil {
			fmt.Printf("write: FAIL %v\n", err)
			failed++
		} else {
			fmt.Printf("write %s: ok (the critic runtime with a dotted child key, escaped; cache.mark)\n", id)
		}
	}
	for _, id := range strings.Split(*follow, ",") {
		if id = strings.TrimSpace(id); id == "" {
			continue
		}
		stop, _, err := fig.FollowForm(ctx, id, func(json.RawMessage) {})
		if err != nil {
			fmt.Printf("follow %s: FAIL %v\n", id, err)
			failed++
			continue
		}
		stop()
		fmt.Printf("follow %s: ok\n", id)
	}
	if failed > 0 {
		return fmt.Errorf("%d probe step(s) failed", failed)
	}
	return nil
}

// sameSocket says whether a and b are one file once symlinks are resolved (a symlinked figaro-probe dir must not
// reach the live daemon). Either missing: not the same (the dial then fails on its own).
func sameSocket(a, b string) bool {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	if ra == rb {
		return true
	}
	fa, err := os.Stat(ra)
	if err != nil {
		return false
	}
	fb, err := os.Stat(rb)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

// probeWrite is --write: the form it minted, or the first refused step. The form is never removed (ebac holds no
// kill grant): run --write against a scratch daemon only. It writes the critic runtime the way every round does (an
// EbacState through Store.Commit, so its keys go out escaped and marked), with a child key holding a dot, and reads it
// back unescaped; then cache.mark. With raw it first writes the same member UNESCAPED: the shape figaro >= 0.103.2
// refuses, so on such a daemon that step must fail (the control that the escaped write is what lands).
func probeWrite(ctx context.Context, fig *figaro.Figaro, raw bool) (string, error) {
	st, err := form.NewStore(fig)
	if err != nil {
		return "", err
	}
	id, err := fig.FormNewUnleased(ctx, "ebac-probe")
	if err != nil {
		return "", fmt.Errorf("mint: %w", err)
	}
	set := func(k, v string) error {
		return st.Commit(ctx, id, func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string) {
			return map[string]json.RawMessage{k: json.RawMessage(v)}, nil
		})
	}
	if raw {
		if err := set("system", `{"ebac":{"runtime":{"children":{"probe-raw.cache":"@probe"}}}}`); err != nil {
			fmt.Printf("write raw (control, expected refused on figaro >= 0.103.2): REFUSED %v\n", err)
		} else {
			fmt.Println("write raw (control): ACCEPTED (this daemon takes a dotted member under system unescaped)")
		}
	}
	sys, err := json.Marshal(map[string]any{"ebac": form.EbacState{Runtime: model.Runtime{Children: map[string]string{"probe-lost.cache": "@probe"}}}})
	if err != nil {
		return id, err
	}
	if err := set("system", string(sys)); err != nil {
		return id, fmt.Errorf("the critic runtime write (escaped, a child key with a dot): %w", err)
	}
	var got form.EbacState
	if err := st.Commit(ctx, id, func(_ map[string]json.RawMessage, s form.EbacState) (map[string]json.RawMessage, []string) {
		got = s
		return nil, nil
	}); err != nil {
		return id, fmt.Errorf("read back: %w", err)
	}
	if got.Runtime.Children["probe-lost.cache"] != "@probe" {
		return id, fmt.Errorf("read back: runtime children %v, want probe-lost.cache", got.Runtime.Children)
	}
	if err := set("cache", `{"mark":"probe"}`); err != nil {
		return id, fmt.Errorf("cache.mark: %w", err)
	}
	keys, _, err := fig.FormRaw(ctx, id)
	if err != nil {
		return id, fmt.Errorf("read back: %w", err)
	}
	if string(keys["cache"]) != `{"mark":"probe"}` {
		return id, fmt.Errorf("read back: cache %s", keys["cache"])
	}
	return id, nil
}
