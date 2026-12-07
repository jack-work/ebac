package poll

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/livetest"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// live150 is a keel-branches critic run through the core against a real
// daemon (EBAC_LIVE=1; or a disposable one), with the form budget set
// through the trusted figaro_segment_size so a write is refused by the real
// budget check, not a stub.
type live150 struct {
	t     *testing.T
	ctx   context.Context
	f     *figaro.Figaro
	st    *form.Store
	p     *Poller
	out   *strings.Builder
	name  string
	form  string
	reply func(req plugin.Request) (*plugin.Reply, error)
}

func newLive150(t *testing.T, tag string) *live150 {
	t.Helper()
	if os.Getenv("EBAC_LIVE") != "1" {
		t.Skip("set EBAC_LIVE=1 to run against a (disposable) figaro daemon")
	}
	l := &live150{t: t, ctx: context.Background(), out: &strings.Builder{}}
	l.f = figaro.NewFigaro("")
	t.Cleanup(func() { _ = l.f.Close() })
	st, err := form.NewStore(l.f)
	if err != nil {
		t.Fatal(err)
	}
	st.Root = t.TempDir()
	l.st = st
	if l.form, err = l.f.FormNew(l.ctx, "ebac-livetest-150-"+tag); err != nil {
		t.Fatal(err)
	}
	livetest.Remove(t, l.f, l.form)
	l.name = "livetest-150-" + tag + "-" + strings.TrimPrefix(l.form, "@")[:6]
	w := &model.Critic{Name: l.name, Source: model.SourceKeelBranches, FormID: l.form, EverySec: 120, CreatedAt: time.Now().UTC(),
		Branches: &model.KeelBranches{Repo: "acme/widgets"}}
	if err := st.SaveCriticRecordingForTest(l.ctx, w); err != nil {
		t.Fatal(err)
	}
	handle := func(_ context.Context, req plugin.Request) (*plugin.Reply, error) { return l.reply(req) }
	l.p = &Poller{Store: st, Fig: l.f, Out: l.out, Plugins: plugin.InProc{"keel": handle}}
	t.Cleanup(func() { form.ResetTrusted(model.TrustedConfigPath) })
	return l
}

// budget sets the form budget to size bytes (through figaro_segment_size).
func (l *live150) budget(size int) {
	l.t.Helper()
	path := filepath.Join(l.t.TempDir(), "config.json")
	seg := size / 3 * 32
	if err := os.WriteFile(path, model.MustJSON(map[string]any{"trusted": map[string]any{"forge_hosts": []string{"forge.example"}, "figaro_segment_size": seg}}), 0o644); err != nil {
		l.t.Fatal(err)
	}
	form.ResetTrusted(path)
}

func (l *live150) formSize() int {
	l.t.Helper()
	k, _, err := l.f.FormRaw(l.ctx, l.form)
	if err != nil {
		l.t.Fatal(err)
	}
	return len(model.MustJSON(k))
}

func (l *live150) forms() int {
	l.t.Helper()
	n := 0
	for i := 0; i < 40; i++ {
		ids, err := l.f.FormsNamed(l.ctx, fmt.Sprintf("ebac-%s-user-o--topic-%03d", l.name, i))
		if err != nil {
			l.t.Fatal(err)
		}
		n += len(ids)
	}
	return n
}

func childWrites(n int, done bool) func(plugin.Request) (*plugin.Reply, error) {
	return func(req plugin.Request) (*plugin.Reply, error) {
		c := req.Critic
		r := &plugin.Reply{Critic: &c, Done: done}
		for i := 0; i < n; i++ {
			r.Forms = append(r.Forms, plugin.FormWrite{Key: fmt.Sprintf("user-o--topic-%03d", i),
				Set: map[string]json.RawMessage{"branch": json.RawMessage(fmt.Sprintf(`"work/user-o/topic-%03d"`, i))}})
		}
		return r, nil
	}
}

// #150 review B1, the real path: the round's pre-mint save LANDS, it mints
// 40 children, its post-mint save (children map +40) is REFUSED by the real
// budget. The next round must mint NOTHING: the pre-mint save must not end
// the refusal. (At d2e49ea the pre-mint save cleared it and every round
// re-minted all 40.)
func TestLive150APreMintSaveDoesNotEndTheRefusal(t *testing.T) {
	l := newLive150(t, "b1")
	l.reply = childWrites(40, false) // not Done: the main path (pre-mint SaveRound, landForms, SaveCritic)
	l.budget(l.formSize() + 1200)    // the pre-mint save fits; +40 children (~2 KB) does not
	_ = l.p.Poll(l.ctx, l.name)
	if _, refused := l.st.StateRefused(l.form); !refused {
		t.Fatalf("control: round 1's post-mint save was not refused, the row proves nothing\n%s", l.out.String())
	}
	minted := l.forms()
	if minted == 0 {
		t.Fatalf("control: round 1 minted nothing\n%s", l.out.String())
	}
	l.out.Reset()
	_ = l.p.Poll(l.ctx, l.name)
	if n := l.forms(); n != minted {
		t.Fatalf("round 2 minted %d more children after a refused state write (re-mint storm)\n%s", n-minted, l.out.String())
	}
	if !strings.Contains(l.out.String(), "NOT minted") {
		t.Fatalf("round 2's skipped mints were not said\n%s", l.out.String())
	}
}

// #150 review B2, the real path: a refused CHILD write (one child over the
// budget) over two full rounds raises no ALARM and no own-state record; a
// refused own SaveCritic on the failed-plugin path DOES alarm.
func TestLive150TheAlarmIsTheCriticsOwnRefusalOnly(t *testing.T) {
	l := newLive150(t, "b2")
	big := strings.Repeat("x", 4000)
	l.reply = func(req plugin.Request) (*plugin.Reply, error) {
		c := req.Critic
		return &plugin.Reply{Critic: &c, Done: true, Forms: []plugin.FormWrite{{Key: "user-o--big",
			Set: map[string]json.RawMessage{"branch": json.RawMessage(`"` + big + `"`)}}}}, nil
	}
	l.budget(l.formSize() + 3000) // the critic form fits; the 4 KB child does not
	var wakes []string
	old := alarmWake
	alarmWake = func(_ *Poller, _ context.Context, _ *model.Critic, msg string) { wakes = append(wakes, msg) }
	t.Cleanup(func() { alarmWake = old })
	for i := 0; i < 2; i++ {
		_ = l.p.Poll(l.ctx, l.name)
	}
	if !strings.Contains(l.out.String(), "refused") {
		t.Fatalf("control: the child write was not refused, the row proves nothing\n%s", l.out.String())
	}
	if strings.Contains(l.out.String(), "ALARM") || len(wakes) != 0 {
		t.Fatalf("a refused CHILD write raised the own-state alarm (wakes %d)\n%s", len(wakes), l.out.String())
	}
	if _, refused := l.st.StateRefused(l.form); refused {
		t.Fatal("a refused child write left an own-state refusal (minting would block)")
	}

	// The failed-plugin path: the plugin errs, its SaveCritic (failure count,
	// last error) is refused: the round's error is the plugin's, yet it alarms.
	l.out.Reset()
	l.reply = func(plugin.Request) (*plugin.Reply, error) { return nil, fmt.Errorf("keel: %s", strings.Repeat("e", 3000)) }
	l.budget(l.formSize() + 100)
	_ = l.p.Poll(l.ctx, l.name)
	if _, refused := l.st.StateRefused(l.form); !refused {
		t.Fatalf("control: the failed-plugin SaveCritic was not refused\n%s", l.out.String())
	}
	if !strings.Contains(l.out.String(), "ALARM") || len(wakes) != 1 {
		t.Fatalf("a refused own save on the failed-plugin path did not alarm (wakes %d)\n%s", len(wakes), l.out.String())
	}
}
