package keel

import (
	"context"
	"testing"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func quietCritic() *model.Critic {
	return &model.Critic{Name: "quiet-review", Mode: model.ModeKeel, Source: "keel-threads", FormID: "@0e0e0e0e", Keel: feedRef()}
}

func quietRound(t *testing.T, cl *Client, w *model.Critic) *plugin.Reply {
	t.Helper()
	w.Runtime.Round++
	rep, err := Plugin{Client: cl}.Handle(context.Background(), plugin.Request{Op: plugin.OpRound, Critic: *w, Seat: "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Critic != nil {
		*w = *rep.Critic
	}
	return rep
}

func withFeedWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := feedWait
	feedWait = d
	t.Cleanup(func() { feedWait = old })
}

func TestAHeldPollThatHeardNothingIsQuiet(t *testing.T) {
	withFeedWait(t, 20*time.Millisecond)
	q := th("t1", false, cm("g1", gluck, "old"))
	f := &fakeKeel{threads: byPathOf(q), events: []FeedEvent{ev(1, "comment.created", "t1", "g1", "admin", gluck)}}
	cl, w := unixKeel(t, f), quietCritic()

	if rep := quietRound(t, cl, w); rep.Quiet {
		t.Fatal("the baseline round read every thread and was called quiet")
	}
	if rep := quietRound(t, cl, w); !rep.Quiet || rep.Error != "" {
		t.Fatalf("a poll that returned no events: quiet %v error %q", rep.Quiet, rep.Error)
	}

	q.Comments = append(q.Comments, cm("g2", gluck, "new"))
	f.mu.Lock()
	f.threads = byPathOf(q)
	f.events = append(f.events, ev(2, "comment.created", "t1", "g2", "admin", gluck))
	f.mu.Unlock()
	rep := quietRound(t, cl, w)
	if rep.Quiet || len(rep.Events) != 1 {
		t.Fatalf("a poll that returned a comment: quiet %v events %d", rep.Quiet, len(rep.Events))
	}
	if rep := quietRound(t, cl, w); !rep.Quiet {
		t.Fatal("the poll after the comment heard nothing and was not quiet")
	}
}

func TestAPollWithNoWaitIsNeverQuiet(t *testing.T) {
	withFeedWait(t, 0)
	f := &fakeKeel{threads: byPathOf(th("t1", false, cm("g1", gluck, "old")))}
	cl, w := unixKeel(t, f), quietCritic()
	quietRound(t, cl, w)
	if rep := quietRound(t, cl, w); rep.Quiet {
		t.Fatal("a feed read with no wait is not a long-poll")
	}
}

func TestAFailedPollIsNeverQuiet(t *testing.T) {
	withFeedWait(t, 20*time.Millisecond)
	f := &fakeKeel{threads: byPathOf(th("t1", false, cm("g1", gluck, "old")))}
	cl, w := unixKeel(t, f), quietCritic()
	quietRound(t, cl, w)
	f.mu.Lock()
	f.status = 500
	f.mu.Unlock()
	if rep := quietRound(t, cl, w); rep.Quiet || rep.Error == "" {
		t.Fatalf("a 500: quiet %v error %q", rep.Quiet, rep.Error)
	}
}
