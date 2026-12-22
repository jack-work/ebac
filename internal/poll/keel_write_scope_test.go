package poll

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// A keel post's writer role must be one of the critic's trusted writers ("*": any). One row per arm, each with its
// rejecting or accepting input.
func TestAuthorizeKeelWriters(t *testing.T) {
	const aria, form = "000000aa31ef318df6abd5ffbfe69868", "@000000a59578e0502343dbd0f6679c7c"
	cases := []struct {
		description string
		writers     []string
		role        string
		want        string // "" = accepted
	}{
		{"no writers: refused", nil, "strategist", "this critic has no keel writers: they come from ebac's trusted config (authority.keel_writers, with keel_repo), not from its form"},
		{"empty writers: refused", []string{}, "strategist", "this critic has no keel writers: they come from ebac's trusted config (authority.keel_writers, with keel_repo), not from its form"},
		{"the one writer: accepted", []string{"strategist"}, "strategist", ""},
		{"another role: refused", []string{"strategist"}, "builder", "role builder may not write through this critic (its writers: strategist)"},
		{"a role that only prefixes a writer: refused", []string{"strategist"}, "strategist-2", "role strategist-2 may not write through this critic (its writers: strategist)"},
		{"second of two writers: accepted", []string{"strategist", "builder"}, "builder", ""},
		{"any role (*): accepted", []string{"*"}, "builder", ""},
	}
	for _, c := range cases {
		w := &model.Critic{Name: "k", Mode: model.ModeKeel, Source: "keel-threads", Write: true,
			Keel: &model.KeelRef{Repo: "team/notes", Writers: c.writers}}
		p := &model.Post{PR: "team/notes", ReplyTo: "t1", Body: "x", ByAria: aria, ByRole: c.role, ByRoleForm: form}
		if got := Authorize(w, nil, "jack", p); got != c.want {
			t.Errorf("%s: %q, want %q", c.description, got, c.want)
		}
	}
}

// useStampKey points ebac's stamp key at a fresh 32-byte key for the test.
func useStampKey(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stamp.key")
	t.Setenv("EBAC_STAMP_KEY", p)
	key, err := identity.LoadKey(p, true)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// The flush sends a keel post only when `ebac post`'s stamp verifies: a post written or edited on the form by hand
// is refused. One row per stamped field, each edited after stamping; RED if a field leaves KeelPostStampFields.
func TestKeelStampChecker(t *testing.T) {
	key := useStampKey(t)
	w := &model.Critic{Name: "keel-notes", FormID: "@000000a59578e0502343dbd0f6679c7c", Mode: model.ModeKeel}
	base := func() *model.Post {
		return &model.Post{PR: "team/notes", ReplyTo: "t1", Body: "answered", ByAria: "000000aa31ef318df6abd5ffbfe69868",
			ByRole: "strategist", ByRoleForm: "@000000ab"}
	}
	stamped := func() *model.Post {
		p := base()
		p.Stamp = identity.Stamp(key, model.KeelPostStampFields(w.FormID, w.Name, "p1", p)...)
		return p
	}
	const refused = "unstamped or edited: a keel post is written by `ebac post`, which stamps it; a post set on the form by hand is never sent"
	cases := []struct {
		description string
		id          string
		post        func() *model.Post
		want        string
	}{
		{"stamped by ebac post: sent", "p1", stamped, ""},
		{"no stamp (set by hand): refused", "p1", base, refused},
		{"stamp of another post id: refused", "p2", stamped, refused},
		{"body edited: refused", "p1", func() *model.Post { p := stamped(); p.Body = "answered!"; return p }, refused},
		{"reply_to edited: refused", "p1", func() *model.Post { p := stamped(); p.ReplyTo = "t2"; return p }, refused},
		{"writer aria edited: refused", "p1", func() *model.Post { p := stamped(); p.ByAria = "000000bb31ef318df6abd5ffbfe69868"; return p }, refused},
		{"writer role edited: refused", "p1", func() *model.Post { p := stamped(); p.ByRole = "builder"; return p }, refused},
		{"role form edited: refused", "p1", func() *model.Post { p := stamped(); p.ByRoleForm = "@000000ac"; return p }, refused},
		{"repo edited: refused", "p1", func() *model.Post { p := stamped(); p.PR = "team/other"; return p }, refused},
		{"resolve added: refused", "p1", func() *model.Post { p := stamped(); p.Resolve = true; return p }, refused},
		{"path and line added: refused", "p1", func() *model.Post { p := stamped(); p.Path, p.Line = "a.md", 1; return p }, refused},
		{"path alone added: refused", "p1", func() *model.Post { p := stamped(); p.Path = "a.md"; return p }, refused},
		{"line alone added: refused", "p1", func() *model.Post { p := stamped(); p.Line = 1; return p }, refused},
		{"rev added: refused", "p1", func() *model.Post { p := stamped(); p.Rev = "abc"; return p }, refused},
		{"stamp in upper case: still verifies", "p1", func() *model.Post { p := stamped(); p.Stamp = strings.ToUpper(p.Stamp); return p }, ""},
		{"stamp garbage: refused", "p1", func() *model.Post { p := base(); p.Stamp = "a]b[c"; return p }, refused},
	}
	for _, c := range cases {
		if got := keelStampChecker(w)(c.id, c.post()); got != c.want {
			t.Errorf("%s: %q, want %q", c.description, got, c.want)
		}
	}
	if tag := model.KeelPostStampFields(w.FormID, w.Name, "p1", base())[0]; tag != "keel-post/v1" {
		t.Errorf("a post's stamp opens with %q: without its own tag another record's stamp could stand for it", tag)
	}
	// A stamp made for another critic (form id or name) does not verify here.
	other := *w
	other.FormID = "@000000a59578e0502343dbd0f6679c7d"
	if got := keelStampChecker(&other)("p1", stamped()); got != refused {
		t.Errorf("another critic's form: %q", got)
	}
	other = *w
	other.Name = "keel-other"
	if got := keelStampChecker(&other)("p1", stamped()); got != refused {
		t.Errorf("another critic's name: %q", got)
	}
	// Not a keel critic: no stamp asked for.
	gh := &model.Critic{Name: "pr-watch", Mode: model.ModeReview}
	if got := keelStampChecker(gh)("p1", base()); got != "" {
		t.Errorf("forge critic: %q", got)
	}
}

// No readable key: every keel post is refused (fail closed), naming the key.
func TestKeelStampCheckerWithoutAKeyRefuses(t *testing.T) {
	p := filepath.Join(t.TempDir(), "absent.key")
	t.Setenv("EBAC_STAMP_KEY", p)
	w := &model.Critic{Name: "k", FormID: "@000000a59578e0502343dbd0f6679c7c", Mode: model.ModeKeel}
	got := keelStampChecker(w)("p1", &model.Post{Stamp: "00"})
	if !strings.HasPrefix(got, "stamp check: stamp key "+p+": ") {
		t.Fatalf("no key: %q", got)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatalf("the flush made a key: it must only read one")
	}
}

// The flush's send step (post) refuses a keel post whose stamp does not verify before the plugin sees it, and sends
// the stamped one beside it. RED if post() stops checking stamps.
func TestPostRefusesAnUnstampedKeelPostBeforeThePlugin(t *testing.T) {
	key := useStampKey(t)
	cw := &countWriter{}
	p := &Poller{Out: io.Discard, Plugins: plugin.InProc{"keel": cw.handle},
		RoleCheck: func(context.Context, string, string) (string, string, error) { return poolForm, "", nil }}
	w := &model.Critic{Name: "k", FormID: "@000000a59578e0502343dbd0f6679c7c", Mode: model.ModeKeel, Source: "keel-threads",
		Write: true, Keel: &model.KeelRef{Repo: "team/notes", Writers: []string{"reviewer"}}}
	mk := func(body string) *model.Post {
		return &model.Post{PR: "team/notes", ReplyTo: "t1", Body: body, ByAria: holderAria, ByRole: "reviewer", ByRoleForm: poolForm}
	}
	hand, stamped := mk("set by hand"), mk("written by ebac post")
	stamped.Stamp = identity.Stamp(key, model.KeelPostStampFields(w.FormID, w.Name, "ok", stamped)...)
	p.post(context.Background(), w, nil, map[string]*model.Post{"hand": hand, "ok": stamped})
	if cw.n != 1 || stamped.Sent == nil || hand.Sent != nil ||
		hand.Refused != "unstamped or edited: a keel post is written by `ebac post`, which stamps it; a post set on the form by hand is never sent" {
		t.Fatalf("writes %d hand %+v stamped %+v", cw.n, hand, stamped)
	}
}

// A new thread's path is refused unless canonical, before it is matched against the paths (and so before `ebac post`
// signs it): the traversal row, with its canonical sibling as the control that the paths refuse instead.
func TestAuthorizeKeelRefusesANonCanonicalPathBeforeMatching(t *testing.T) {
	w := &model.Critic{Name: "k", Mode: model.ModeKeel, Source: "keel-threads", Write: true,
		Keel: &model.KeelRef{Repo: "team/notes", Paths: []string{"2026/12/07/pivot/**"}, Writers: []string{"strategist"}}}
	cases := []struct{ description, path, want string }{
		{"inside the grant: accepted", "2026/12/07/pivot/tree.md", ""},
		{"traversal out of the grant: not canonical", "2026/12/07/pivot/../other.md", `path "2026/12/07/pivot/../other.md" is not canonical (relative, cleaned, no ./.. segments)`},
		{"control, the canonical sibling: outside the paths", "2026/12/07/other.md", "path 2026/12/07/other.md is outside this critic's paths [2026/12/07/pivot/**]"},
		{"leading slash: not canonical", "/2026/12/07/pivot/tree.md", `path "/2026/12/07/pivot/tree.md" is not canonical (relative, cleaned, no ./.. segments)`},
	}
	for _, c := range cases {
		p := &model.Post{PR: "team/notes", Path: c.path, Line: 1, Body: "x", ByAria: "000000aa31ef318df6abd5ffbfe69868", ByRole: "strategist", ByRoleForm: "@000000ab"}
		if got := Authorize(w, nil, "jack", p); got != c.want {
			t.Errorf("%s: %q, want %q", c.description, got, c.want)
		}
	}
}
