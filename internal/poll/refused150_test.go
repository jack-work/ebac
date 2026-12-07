package poll

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// #150 (d): a critic whose last state write was refused mints NOTHING: a
// write to a key with no recorded child is skipped (and said), never sent to
// figaro, because the id it would mint is lost with the refused state and
// the next round would mint it again (keel-work: ~9,450 copies, 12-01..04).
// The control: with no marker the same write goes to figaro (here: a nil
// daemon, so reaching it panics).
func TestARefusedStateWriteMintsNothingNextRound(t *testing.T) {
	st := &form.Store{Root: t.TempDir()}
	w := &model.Critic{Name: "keel-work", FormID: "@0000000000000000000000000000c150", Source: model.SourceKeelBranches}
	w.Runtime.Children = map[string]string{}
	var out strings.Builder
	p := &Poller{Store: st, Out: &out}
	fw := plugin.FormWrite{Key: "user-o--topic-1", Set: map[string]json.RawMessage{"head": json.RawMessage(`"abc"`)}}

	reached := func() (hit bool) {
		defer func() {
			if r := recover(); r != nil {
				hit = true
			}
		}()
		_ = p.writeChild(context.Background(), w, fw)
		return false
	}
	if !reached() {
		t.Fatal("control: with no refusal the mint did not reach figaro, the row proves nothing")
	}

	if err := st.MarkStateRefused(w.FormID, errOverBudgetForTest(), nil); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if reached() {
		t.Fatalf("a critic whose state write was refused minted a child\n%s", out.String())
	}
	if len(w.Runtime.Children) != 0 {
		t.Fatalf("children %v, want none", w.Runtime.Children)
	}
	if !strings.Contains(out.String(), "user-o--topic-1 NOT minted") {
		t.Fatalf("the skipped mint was not said: %q", out.String())
	}
}

// #150 (c): a refused critic state write raises the ALARM: logged every
// round, the alert target woken at most once per AlarmEvery.
func TestARefusedStateWriteAlarmsOncePerWindow(t *testing.T) {
	st := &form.Store{Root: t.TempDir()}
	w := &model.Critic{Name: "keel-work", FormID: "@0000000000000000000000000000c150"}
	var out strings.Builder
	p := &Poller{Store: st, Out: &out}
	var wakes []string
	old := alarmWake
	alarmWake = func(_ *Poller, _ context.Context, _ *model.Critic, msg string) { wakes = append(wakes, msg) }
	t.Cleanup(func() { alarmWake = old })

	if err := st.MarkStateRefused(w.FormID, errOverBudgetForTest(), nil); err != nil {
		t.Fatal(err)
	}
	round := func() {
		r, ok := st.StateRefused(w.FormID)
		if !ok {
			t.Fatal("no refusal recorded")
		}
		p.alarmRefused(context.Background(), w, r)
	}
	round()
	round()
	if n := strings.Count(out.String(), "ALARM"); n != 2 {
		t.Fatalf("ALARM logged %d times over 2 rounds, want 2\n%s", n, out.String())
	}
	if len(wakes) != 1 || !strings.Contains(wakes[0], "refused") {
		t.Fatalf("wakes %q, want exactly one", wakes)
	}
	// Past the window it wakes again.
	if err := st.NoteAlarmed(w.FormID, time.Now().Add(-AlarmEvery-time.Minute)); err != nil {
		t.Fatal(err)
	}
	round()
	if len(wakes) != 2 {
		t.Fatalf("after %s no second wake: %q", AlarmEvery, wakes)
	}
}

func errOverBudgetForTest() error {
	return &budgetErr{}
}

type budgetErr struct{}

func (*budgetErr) Error() string {
	return "write @f150 refused: form state over budget: form state would be 258658 B, over the 196608 B budget"
}
func (*budgetErr) Unwrap() error { return form.ErrOverBudget }

// #150 review B2: the alarm is the critic's OWN refusal record, never the
// round's error: a refused child (or keys) write with no own refusal raises
// nothing over two rounds; an own refusal alarms even when the round's error
// is something else (the failed-plugin path drops its SaveCritic error).
func TestTheAlarmIsTheCriticsOwnRefusal(t *testing.T) {
	st := &form.Store{Root: t.TempDir()}
	w := &model.Critic{Name: "keel-work", FormID: "@0000000000000000000000000000c150"}
	var out strings.Builder
	p := &Poller{Store: st, Out: &out}
	var wakes []string
	old := alarmWake
	alarmWake = func(_ *Poller, _ context.Context, _ *model.Critic, msg string) { wakes = append(wakes, msg) }
	t.Cleanup(func() { alarmWake = old })

	childRefused := errOverBudgetForTest() // a CHILD form's write refused: no own-state record
	p.endRound(context.Background(), w, childRefused)
	p.endRound(context.Background(), w, childRefused)
	if strings.Contains(out.String(), "ALARM") || len(wakes) != 0 {
		t.Fatalf("a refused child write raised the own-state alarm (wakes %d)\n%s", len(wakes), out.String())
	}
	if err := st.MarkStateRefused(w.FormID, errOverBudgetForTest(), nil); err != nil {
		t.Fatal(err)
	}
	p.endRound(context.Background(), w, fmt.Errorf("keel-work: plugin keel: crashed"))
	if !strings.Contains(out.String(), "ALARM") || len(wakes) != 1 {
		t.Fatalf("an own refusal on a failed-plugin round did not alarm (wakes %d)\n%s", len(wakes), out.String())
	}
}

// #150 r2 B1 (round 2 review), three rounds through the poller's child
// writes and the critic's own save: round 1 mints children A and B and its
// own save is REFUSED; rounds 2 and 3 (state reloaded from the last LANDED
// save) write A only, and round 2's save lands. Each child is minted ONCE in
// all: round 2 writes A to its recorded id (no twin, no skip), the landed save
// carries B back too, only then the refusal ends; the alert target is woken
// once. At e341b7b round 2's save ended the refusal without A or B and round 3
// minted a twin of A (and so on every two rounds).
func TestThreeRoundsMintTheLostChildrenOnce(t *testing.T) {
	ctx := context.Background()
	st := &form.Store{Root: t.TempDir()}
	const critic = "@0000000000000000000000000000c150"
	refuse := true
	st.CommitFn = func(_ context.Context, id string, build func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string)) error {
		build(map[string]json.RawMessage{}, form.EbacState{})
		if id == critic && refuse {
			return fmt.Errorf("write %s refused: %w: form state would be 300 B, over the 200 B budget", id, form.ErrOverBudget)
		}
		return nil
	}
	mints := 0
	var out strings.Builder
	p := &Poller{Store: st, Out: &out, Mint: func(context.Context, string) (string, error) {
		mints++
		return fmt.Sprintf("@%032x", mints), nil
	}}
	wakes := 0
	old := alarmWake
	alarmWake = func(*Poller, context.Context, *model.Critic, string) { wakes++ }
	t.Cleanup(func() { alarmWake = old })

	saved := map[string]string{} // the critic's children as its last LANDED save holds them
	write := func(key string) plugin.FormWrite {
		return plugin.FormWrite{Key: key, Set: map[string]json.RawMessage{"head": json.RawMessage(`"abc"`)}}
	}
	round := func(n int, keys ...string) {
		w := &model.Critic{Name: "keel-work", FormID: critic, Source: model.SourceKeelBranches, EverySec: 120,
			CreatedAt: time.Unix(0, 0).UTC(), Branches: &model.KeelBranches{Repo: "acme/widgets"}}
		w.Runtime.Children = map[string]string{}
		for k, v := range saved {
			w.Runtime.Children[k] = v
		}
		for _, k := range keys {
			if err := p.writeChild(ctx, w, write(k)); err != nil {
				t.Fatalf("round %d: child write %s: %v", n, k, err)
			}
		}
		err := st.SaveCritic(ctx, w)
		if err == nil {
			saved = map[string]string{}
			for k, v := range w.Runtime.Children {
				saved[k] = v
			}
		} else if !form.Refused(err) {
			t.Fatalf("round %d: save: %v", n, err)
		}
		p.endRound(ctx, w, err)
	}
	round(1, "user-o--topic-a", "user-o--topic-b")
	if mints != 2 {
		t.Fatalf("control: round 1 minted %d, want 2", mints)
	}
	if _, refused := st.StateRefused(critic); !refused {
		t.Fatal("control: round 1's own save was not refused, the row proves nothing")
	}
	refuse = false
	out.Reset()
	round(2, "user-o--topic-a")
	round(3, "user-o--topic-a")
	if mints != 2 {
		t.Fatalf("%d mints over 3 rounds for 2 children, want 2 (a twin after a refused save)\n%s", mints, out.String())
	}
	if strings.Contains(out.String(), "NOT minted") {
		t.Fatalf("a recorded child's write was skipped instead of written to its id\n%s", out.String())
	}
	if saved["user-o--topic-a"] != fmt.Sprintf("@%032x", 1) || saved["user-o--topic-b"] != fmt.Sprintf("@%032x", 2) {
		t.Fatalf("the landed state holds %v, want A and B under their first ids", saved)
	}
	if _, refused := st.StateRefused(critic); refused {
		t.Fatal("the refusal still stands after a save holding every recorded child")
	}
	if wakes != 1 {
		t.Fatalf("woken %d times, want 1\n%s", wakes, out.String())
	}
}

// #150 r3 N2: a recorded child the critic has since ARCHIVED (kept in
// archived_children) stays archived, and the save that lands still ends the
// refusal: demanding it among the live children would pin the refusal (no
// mints for the critic, a wake every 6 h).
func TestAnArchivedRecordedChildDoesNotPinTheRefusal(t *testing.T) {
	ctx := context.Background()
	st := &form.Store{Root: t.TempDir()}
	const critic = "@0000000000000000000000000000c150"
	st.CommitFn = func(_ context.Context, _ string, build func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string)) error {
		build(map[string]json.RawMessage{}, form.EbacState{})
		return nil
	}
	if err := st.MarkStateRefused(critic, errOverBudgetForTest(), map[string]string{"user-o--old": "@00000000000000000000000000000a01"}); err != nil {
		t.Fatal(err)
	}
	w := &model.Critic{Name: "keel-work", FormID: critic, Source: model.SourceKeelBranches, EverySec: 120,
		CreatedAt: time.Unix(0, 0).UTC(), Branches: &model.KeelBranches{Repo: "acme/widgets"}}
	w.Runtime.ArchivedChildren = map[string]model.ArchivedChild{"user-o--old": {ID: "@00000000000000000000000000000a01", Until: time.Now().Add(time.Hour)}}
	if err := st.SaveCritic(ctx, w); err != nil {
		t.Fatal(err)
	}
	if _, refused := st.StateRefused(critic); refused {
		t.Fatal("a landed save left the refusal standing over a recorded child that is archived (pinned: the critic never mints again)")
	}
	if _, live := w.Runtime.Children["user-o--old"]; live {
		t.Fatal("an archived recorded child was put back among the live children")
	}
}
