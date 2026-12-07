package form

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

// #165 review r1 W2: a critic with no trusted authority and no creation record runs nothing and keeps no queue
// grant, whatever its form carries (fail closed). RED if the no-authority path keeps the form's queue_write.
func TestNoAuthorityKeepsNoQueueGrant(t *testing.T) {
	dir := t.TempDir()
	ResetTrusted(filepath.Join(dir, "absent.json"))
	t.Cleanup(func() { ResetTrusted(model.TrustedConfigPath) })
	old := authorityDir
	authorityDir = filepath.Join(dir, "authority")
	t.Cleanup(func() { authorityDir = old })
	b, _ := json.Marshal(map[string]any{"name": "gh-cache", "source": "github-cache", "write": true,
		"queue_write": map[string]any{"forms": []string{"@00000000000000000000000000000bad"}}})
	w, err := (&CriticForm{ID: "@f165", Keys: map[string]json.RawMessage{model.CriticKey: b}}).Critic()
	if err != nil {
		t.Fatal(err)
	}
	if !w.NoAuthority || w.QueueWrite != nil || w.Source != "" {
		t.Fatalf("no authority: NoAuthority %v queue_write %+v source %q", w.NoAuthority, w.QueueWrite, w.Source)
	}
}
