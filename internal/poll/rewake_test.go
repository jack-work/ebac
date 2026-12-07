package poll

import (
	"bytes"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// A plugin's timed wakes reach the scheduler; one unreadable or further than MaxRewake is dropped (logged).
// RED if rewake drops a valid time, passes an invalid one, or ignores the bound.
func TestRewakeHandsDueTimesToTheScheduler(t *testing.T) {
	var out bytes.Buffer
	got := map[string]time.Time{}
	p := &Poller{Out: &out, Rewake: func(critic, key string, at time.Time) {
		if critic != "cache" {
			t.Fatalf("critic %q", critic)
		}
		got[key] = at
	}}
	soon := time.Now().Add(30 * time.Second).UTC().Truncate(time.Second)
	rep := &plugin.Reply{Rewake: map[string]string{
		"a": soon.Format(time.RFC3339Nano),
		"b": "not a time",
		"c": time.Now().Add(MaxRewake + time.Minute).UTC().Format(time.RFC3339Nano),
	}}
	p.rewake(&model.Critic{Name: "cache"}, rep)
	if len(got) != 1 || !got["a"].Equal(soon) {
		t.Fatalf("got %v", got)
	}
	if n := bytes.Count(out.Bytes(), []byte("dropped")); n != 2 {
		t.Fatalf("%d drops logged:\n%s", n, out.String())
	}
	(&Poller{Out: &out}).rewake(&model.Critic{Name: "cache"}, rep) // no scheduler (a poll by hand): nothing, no panic
}
