package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/sdk/model"
)

// `ebac post`'s last step stamps a keel post so the flush sends it, and stamps nothing it refuses. RED if authorizeAndStamp stops stamping (the flush would refuse every keel post).
func TestAuthorizeAndStampMakesAPostTheFlushSends(t *testing.T) {
	t.Setenv("EBAC_STAMP_KEY", filepath.Join(t.TempDir(), "stamp.key"))
	keel := &model.Critic{Name: "keel-notes", FormID: "@000000a59578e0502343dbd0f6679c7c", Mode: model.ModeKeel,
		Source: "keel-threads", Write: true, Keel: &model.KeelRef{Repo: "team/notes", Writers: []string{"strategist"}}}
	post := &model.Post{PR: "team/notes", ReplyTo: "t1", Body: "answered", ByAria: "000000aa31ef318df6abd5ffbfe69868",
		ByRole: "strategist", ByRoleForm: "@000000ab"}
	if err := authorizeAndStamp(keel, nil, "p1", post); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if why := poll.KeelPostStampRefusal(keel, "p1", post); why != "" {
		t.Fatalf("the flush refuses what ebac post wrote: %s", why)
	}
	// A refused post is not stamped (and not written).
	other := &model.Post{PR: "team/notes", ReplyTo: "t1", Body: "x", ByAria: "000000aa31ef318df6abd5ffbfe69868",
		ByRole: "builder", ByRoleForm: "@000000ab"}
	if err := authorizeAndStamp(keel, nil, "p2", other); err == nil || err.Error() != "refused: role builder may not write through this critic (its writers: strategist)" || other.Stamp != "" {
		t.Fatalf("writer not allowed: err %v stamp %q", err, other.Stamp)
	}
}

// The form keeps a body as JSON, which replaces bytes that are not UTF-8: the stamp over the raw bytes would never
// verify at the flush. RED if ebac post queues such a body.
func TestPostRefusesABodyThatIsNotUTF8(t *testing.T) {
	p := filepath.Join(t.TempDir(), "body")
	if err := os.WriteFile(p, []byte("caf\xe9"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := cmdPost(context.Background(), globals{}, []string{"--critic", "k", "--body-file", p})
	if err == nil || err.Error() != "refused: the body is not valid UTF-8" {
		t.Fatalf("err %v", err)
	}
}
