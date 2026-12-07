package poll

import (
	"errors"
	"testing"

	"github.com/jack-work/ebac/sdk/plugin"
)

func TestOnlyACleanQuietReplyMakesAQuietRound(t *testing.T) {
	for _, c := range []struct {
		name string
		rep  *plugin.Reply
		err  error
		want bool
	}{
		{"quiet", &plugin.Reply{Quiet: true}, nil, true},
		{"not claimed", &plugin.Reply{}, nil, false},
		{"claimed but the round failed", &plugin.Reply{Quiet: true}, errors.New("apply"), false},
		{"claimed with an error", &plugin.Reply{Quiet: true, Error: "keel 500"}, nil, false},
		{"claimed with a commit to run", &plugin.Reply{Quiet: true, Commit: true}, nil, false},
		{"claimed on an early end", &plugin.Reply{Quiet: true, Done: true}, nil, false},
		{"no reply", nil, nil, false},
	} {
		if got := quietRound(c.rep, c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
