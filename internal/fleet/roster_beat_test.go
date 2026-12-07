package fleet

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jack-work/ebac/internal/form"
)

// BeatOf is the census's one form of kind ebac.daemon; no such form is
// (nil, nil), never an error (the roster then says ebacd is not running).
func TestBeatOfIsTheCensusHeartbeatForm(t *testing.T) {
	beat := &form.CriticForm{ID: "@b", Keys: map[string]json.RawMessage{
		"kind": json.RawMessage(`"ebac.daemon"`), "beat": json.RawMessage(`{"at":"2026-12-01T20:00:00Z","every_s":60}`)}}
	other := &form.CriticForm{ID: "@q", Keys: map[string]json.RawMessage{"kind": json.RawMessage(`"ebac.queue"`)}}
	b, err := BeatOf(&form.Census{Forms: []*form.CriticForm{other, beat}})
	if err != nil || b == nil || !b.At.Equal(time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)) || b.EveryS != 60 {
		t.Fatalf("beat %+v %v; want at 2026-12-01T20:00:00Z every 60 s", b, err)
	}
	if b, err := BeatOf(&form.Census{Forms: []*form.CriticForm{other}}); b != nil || err != nil {
		t.Fatalf("no heartbeat form: %+v %v; want nil, nil", b, err)
	}
}
