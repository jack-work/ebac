package figaro

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/form"
	"github.com/jack-work/figaro/api/message"
	"github.com/jack-work/figaro/api/rpc"

	"github.com/gluck/ebac/internal/figclient"
	"github.com/gluck/ebac/sdk/model"
	"github.com/jack-work/figaro/api/transport"
	"github.com/jack-work/figaro/sdk"
	"github.com/jack-work/jkrpc"
)

// onePatch builds a patch that sets a single top-level key to raw, the
// current shape of a form delta (api/form/patch.go, figaro >=0.30): a Patch
// is now structural (Scalar/Object/List), not the flat {Set,Remove} map
// wire shape older figaro versions used. Object.Set is an unconditional
// upsert regardless of whether the key already exists -- see
// Patch.applyObject in figaro's api/form/patch.go -- so one construction
// covers both "create" and "overwrite" exactly like the old flat Set did.
func onePatch(key string, raw json.RawMessage) message.Patch {
	return message.Patch{Object: &form.ObjectPatch{Set: map[string]form.Value{key: form.NewValue(raw)}}}
}

// Figaro talks to the angelus over its socket, not by forking the CLI.
//
// What this buys, in order of how much it matters:
//
//  1. VERSIONED WRITES. `Set(patch, ifVersion)` refuses a write whose base
//     moved -- "form moved: at version 3, not 2: re-read and retry". Shelling
//     out to `figaro set` has no such gate, so a poll round and the reconciler
//     writing one form clobbered each other silently. Now they cannot.
//  2. Typed responses instead of hand-rolled structs guessed from -j output.
//     (The bug that motivated this: ListResponse's field is Figaros, not
//     Arias, and only the compiler was ever going to say so.)
//  3. No process spawn per call. A poll round made a dozen.
//
// One thing it does NOT buy, measured rather than assumed: role redirection
// is implemented in the CLI, not the daemon. `figaro.qua` against a role's
// own endpoint is refused -- "@x is a form, not a figaro: figaro.qua needs a
// turn loop and a form has none". So Send resolves target-aria itself, per
// call, which preserves late binding exactly as the CLI does it.
type Figaro struct {
	ep      transport.Endpoint
	epErr   error
	Timeout time.Duration

	// CallConns is how many call connections carry aria and form calls
	// (conns.go); set before the first call. ebacd uses more than a CLI.
	CallConns int

	mu       sync.Mutex
	ang      *sdk.Angelus
	calls    []*jkrpc.Client
	next     uint64
	attached map[string]bool

	fmu sync.Mutex
	fol *followConn
	// followDied, when set (tests), runs when a follow connection is seen
	// dead, before its follows end.
	followDied func()
	// dialing, when set (tests), runs before a call connection is dialled.
	dialing func()

	// One store listing in flight, shared (list.go).
	lmu  sync.Mutex
	list *listing
	// listGen moves when this Figaro mints or kills (listChanged).
	listGen uint64
	// listHook, when set (tests), answers a listing instead of the daemon.
	listHook func(context.Context) (*rpc.ListResponse, error)
}

// NewFigaro takes the daemon's endpoint spec (figclient.Endpoint): a socket
// path, unix:/path or wss://host/door; empty discovers it. A bad spec fails
// the first call.
func NewFigaro(spec string) *Figaro {
	ep, err := figclient.Endpoint(spec)
	return &Figaro{ep: ep, epErr: err, Timeout: CallTimeout, CallConns: DefaultCallConns, attached: map[string]bool{}}
}

// AngelusSocket is the local daemon's socket (figclient.LocalSocket).
func AngelusSocket() string { return figclient.LocalSocket() }

func (f *Figaro) Angelus() (*sdk.Angelus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ang != nil {
		return f.ang, nil
	}
	if f.epErr != nil {
		return nil, f.epErr
	}
	a, err := sdk.DialAngelus(f.ep)
	if err != nil {
		return nil, fmt.Errorf("dial angelus at %s: %w (is the daemon running?)", figclient.Describe(f.ep), err)
	}
	f.ang = a
	return a, nil
}

// addr is how figaro >= 0.48 reaches an aria or form: every call goes
// through the daemon's one door with the id carried in the params. The daemon
// no longer hands out a per-aria endpoint, so there is nothing to dial but this.
func (f *Figaro) Addr(id string) sdk.Addr {
	return sdk.Addr{Door: f.ep, ID: id}
}

// Node addresses one aria or form over the shared call connections
// (conns.go), attaching it once per process.
func (f *Figaro) Node(ctx context.Context, id string) (*Node, error) {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	if err := rpc.ValidateAriaRef(id); err != nil {
		return nil, err
	}
	f.mu.Lock()
	if f.attached[id] {
		f.mu.Unlock()
		return &Node{f: f, id: id}, nil
	}
	f.mu.Unlock()

	ang, err := f.Angelus()
	if err != nil {
		return nil, err
	}
	// Attach still matters: it restores a dormant aria or form so the door
	// has someone to route to.
	if _, err := AuditAng(rpc.MethodAttach, id, ang).Attach(ctx, id); err != nil {
		return nil, fmt.Errorf("attach %s: %w", id, Gone(err))
	}
	f.markAttached(id)
	return &Node{f: f, id: id}, nil
}

func (f *Figaro) markAttached(id string) {
	f.mu.Lock()
	f.attached[id] = true
	f.mu.Unlock()
}

func (f *Figaro) Close() error {
	f.closeConns()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attached = map[string]bool{}
	if f.ang != nil {
		err := f.ang.Close()
		f.ang = nil
		return err
	}
	return nil
}

// ---------- forms ----------

// FormNew mints a form named name with a FormLease lifetime (FormNewLease).
func (f *Figaro) FormNew(ctx context.Context, name string) (string, error) {
	return f.FormNewLease(ctx, name, FormLease)
}

// formCreate mints a form named name, with no lifetime: system.ttl is
// owner-held, so FormNewLease sets it through the lifetime broker.
func (f *Figaro) formCreate(ctx context.Context, name string) (string, error) {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	ang, err := f.Angelus()
	if err != nil {
		return "", err
	}
	patch := mintPatch(name)
	resp, err := AuditAng(rpc.MethodFormCreate, "", ang).FormCreate(ctx, "", nil, &patch)
	if err != nil {
		return "", fmt.Errorf("form create: %w", err)
	}
	// A fresh form is live: skip an Attach on the writes that always follow.
	f.markAttached(resp.FormID)
	f.listChanged()
	return resp.FormID, nil
}

// FormRaw returns the form's keys plus the version they were read at. The
// version is the whole point: it is the token a conditional write needs.
func (f *Figaro) FormRaw(ctx context.Context, id string) (map[string]json.RawMessage, uint64, error) {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	c, err := f.Node(ctx, id)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.Form(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", id, Gone(err))
	}
	b, err := json.Marshal(resp.Snapshot)
	if err != nil {
		return nil, 0, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, 0, err
	}
	return m, resp.Version, nil
}

func (f *Figaro) Form(ctx context.Context, id string) (map[string]any, error) {
	raw, _, err := f.FormRaw(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		var a any
		if err := json.Unmarshal(v, &a); err != nil {
			continue
		}
		out[k] = a
	}
	return out, nil
}

// SetJSON writes ONE TOP-LEVEL key to a complete value, conditionally on the
// version it read.
//
// Two rules are enforced here rather than remembered:
//
//   - No dotted keys. Measured 2026-08-25: writing `k` to an object literal
//     and then setting `k.a` produces a FLAT sibling "k.a" beside the nested
//     one, and `unset k.a` then removes the decoy while the real value
//     stands.
//   - Conditional on version, with a bounded re-read-and-retry. A lost update
//     between the poller and the reconciler is silent, and silence is what
//     makes it expensive.
func (f *Figaro) SetJSON(ctx context.Context, id, key string, v any) error {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	if err := validFormKey(key); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", key, err)
	}
	if key == model.CriticKey {
		if _, err := model.CheckCriticKey(b); err != nil {
			return fmt.Errorf("set %s.%s refused: %w", id, key, err)
		}
	}
	c, err := f.Node(ctx, id)
	if err != nil {
		return err
	}
	// Attempts and jitter, both measured rather than guessed: at 4 attempts
	// with no backoff, 8 concurrent writers to one form LOST 4 of 8 keys
	// (live_test.go). Every loser re-read the same version and collided
	// again immediately, so the retries were synchronised rather than
	// spread. Jitter is what actually fixes it; more attempts alone only
	// moves the failure.
	const attempts = 12
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			// 0-2ms, growing, decorrelated per writer.
			d := time.Duration(rand.Int63n(int64(time.Millisecond)*2)) * time.Duration(i)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
			}
		}
		cur, err := c.Form(ctx)
		if err != nil {
			return fmt.Errorf("read %s before write: %w", id, err)
		}
		patch := onePatch(key, json.RawMessage(b))
		if _, err := c.Set(ctx, patch, cur.Version); err != nil {
			if IsVersionConflict(err) {
				// Somebody wrote between our read and our write. Re-read
				// and reapply: our key is whole, so replaying it on the
				// newer base is correct, not a merge.
				lastErr = err
				continue
			}
			return fmt.Errorf("set %s.%s: %w", id, key, err)
		}
		return nil
	}
	// Say what happened. Returning the raw conflict here reads as a single
	// collision rather than sustained contention, and sends the next reader
	// looking in the wrong place.
	return fmt.Errorf("set %s.%s: lost %d version races in a row (last: %v)", id, key, attempts, lastErr)
}

func (f *Figaro) Unset(ctx context.Context, id, key string) error {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	if key == model.CriticKey {
		return fmt.Errorf("unset %s.%s refused: a critic form keeps its critic key (remove the critic with ebac rm)", id, key)
	}
	c, err := f.Node(ctx, id)
	if err != nil {
		return err
	}
	cur, err := c.Form(ctx)
	if err != nil {
		return err
	}
	// Delete's value is what makes the patch invertible; apply itself
	// ignores it (form.Patch.applyObject deletes by key alone), but a
	// zero Value there would make an otherwise-honest patch lie about what
	// it destroyed. Absent already -> Delete of a key that isn't present
	// is a silent no-op on apply, so a zero Value there costs nothing.
	before := form.Value{}
	if raw, ok := cur.Snapshot.Get(key); ok {
		before = form.NewValue(raw)
	}
	patch := message.Patch{Object: &form.ObjectPatch{Delete: map[string]form.Value{key: before}}}
	_, err = c.Set(ctx, patch, cur.Version)
	return err
}

func validFormKey(key string) error {
	for _, r := range key {
		if r == '.' {
			return fmt.Errorf("refusing dotted key %q: ebac writes top-level keys only "+
				"(a dotted write into a literal subtree creates a flat decoy)", key)
		}
	}
	return nil
}

// isVersionConflict recognises the daemon's refusal of a stale base:
// "form moved: at version 3, not 2: re-read and retry".
func IsVersionConflict(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "form moved") ||
		strings.Contains(m, "if-version") ||
		strings.Contains(m, "version conflict")
}

func (f *Figaro) FormRemove(ctx context.Context, id string) error {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	ang, err := f.Angelus()
	if err != nil {
		return err
	}
	f.mu.Lock()
	delete(f.attached, id)
	f.mu.Unlock()
	_, err = AuditAng(rpc.MethodKill, id, ang).Kill(ctx, rpc.KillRequest{FigaroID: id})
	f.listChanged() // even a failed kill may have landed
	return err
}

// ---------- arias ----------

func (f *Figaro) NewAria(ctx context.Context, outfits string) (string, error) {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	ang, err := f.Angelus()
	if err != nil {
		return "", err
	}
	var names []string
	if outfits != "" {
		names = splitComma(outfits)
	}
	resp, err := AuditAng(rpc.MethodCreate, "", ang).Create(ctx, names, nil)
	if err != nil {
		return "", fmt.Errorf("create aria: %w", err)
	}
	f.markAttached(resp.FigaroID)
	f.listChanged()
	return resp.FigaroID, nil
}

// Send reaches whoever holds the role RIGHT NOW.
//
// target-aria is read here, per call, exactly as the CLI reads it, because
// the daemon does not redirect: a role's endpoint refuses figaro.qua. That
// per-call read IS the succession property -- two sends with a recast between
// them land on two different arias.
func (f *Figaro) Send(ctx context.Context, target, prompt string) error {
	aria := target
	if len(target) > 0 && target[0] == '@' {
		form, err := f.Form(ctx, target)
		if err != nil {
			return fmt.Errorf("resolve role %s: %w", target, err)
		}
		held, _ := form["target-aria"].(string)
		if held == "" {
			return fmt.Errorf("%s is a role with no target-aria: cast a figaro into it", target)
		}
		aria = held
	}
	return f.SendTo(ctx, aria, prompt)
}

func (f *Figaro) SendTo(ctx context.Context, ariaID, prompt string) error {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	c, err := f.Node(ctx, ariaID)
	if err != nil {
		return err
	}
	// Qua submits and returns; it does not wait for the turn. That is the
	// fire-and-forget the heartbeat requires -- a poller that blocks on a
	// review turn is not a heartbeat.
	if _, _, err := c.Qua(ctx, prompt, nil); err != nil {
		return fmt.Errorf("send to %s: %w", ariaID, err)
	}
	return nil
}

func (f *Figaro) Cast(ctx context.Context, aria, formID string) error {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	c, err := f.Node(ctx, aria)
	if err != nil {
		return err
	}
	if _, err := c.Cast(ctx, rpc.CastRequest{FormID: formID}); err != nil {
		return fmt.Errorf("cast %s into %s: %w", aria, formID, err)
	}
	return nil
}

// AriaExists reports whether an id still resolves. `dormant` means UNLOADED,
// not gone: collapsing a state into an absence is how a fleet audit once
// published nine live arias as reaped.
func (f *Figaro) AriaExists(ctx context.Context, id string) bool {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	if id == "" {
		return false
	}
	ang, err := f.Angelus()
	if err != nil {
		return false
	}
	if _, err := AuditAng(rpc.MethodAttach, id, ang).Attach(ctx, id); err != nil {
		return false
	}
	return true
}

// FormsNamed lists figaro once and returns the ids of the unbound forms
// named exactly name, from the rows alone: no form is read (#156: finding
// one form used to read every form in figaro).
func (f *Figaro) FormsNamed(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	resp, err := f.ListGlobal(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range resp.Figaros {
		if r.Kind == "form" && r.Name == name && len(r.ID) > 0 && r.ID[0] == '@' {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

func splitComma(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// patchOf builds a one-key patch. Test helper kept beside the encoder it
// must agree with.
func patchOf(key string, v any) message.Patch {
	b, _ := json.Marshal(v)
	return onePatch(key, json.RawMessage(b))
}

// SetJSONIfVersion writes one key conditionally on an EXTERNALLY supplied
// version, and does not retry.
//
// This is the difference between a write and a CLAIM. SetJSON re-reads on
// conflict and reapplies, which is right for a projection whose value is
// whole and idempotent. A queue claim must NOT do that: re-reading would
// re-examine a queue that has changed, and the caller's decision about WHICH
// item to take was made against the version it quotes here. On conflict the
// caller re-reads the queue and decides again.
func (f *Figaro) SetJSONIfVersion(ctx context.Context, id, key string, v any, version uint64) error {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	if err := validFormKey(key); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode %s: %w", key, err)
	}
	if key == model.CriticKey {
		if _, err := model.CheckCriticKey(b); err != nil {
			return fmt.Errorf("set %s.%s refused: %w", id, key, err)
		}
	}
	c, err := f.Node(ctx, id)
	if err != nil {
		return err
	}
	patch := onePatch(key, json.RawMessage(b))
	if _, err := c.Set(ctx, patch, version); err != nil {
		return err
	}
	return nil
}

// IsRefused reports figaro's authz refusal of an RPC ("none grants <verb> here", code -32020), as opposed to any other
// failure. uid ebac holds no fork, kill or sandbox `use` grant (GO-20261104-ebac-narrow), so a mint, fork or kill is refused.
func IsRefused(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "-32020") || strings.Contains(m, "none grants")
}

// MintHint is the operator's way round a refused mint: create the seat as its owner, then cast it.
const MintHint = "ebac holds no grant to mint an aria: create the seat as gluck (figaro new -O default -j), then ebac cast --critic <name> --aria <id>"

// ListArias is the aria store (conversations and forms; the null and outfit
// anchors are skipped), each row copied field by field into model.Aria.
func (f *Figaro) ListArias(ctx context.Context) ([]model.Aria, error) {
	ctx, cancel := f.bound(ctx)
	defer cancel()
	resp, err := f.ListGlobal(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Aria, 0, len(resp.Figaros))
	for _, r := range resp.Figaros {
		if r.Kind == "null" || r.Kind == "outfit" {
			continue
		}
		out = append(out, model.Aria{ID: r.ID, Handle: r.Handle, Kind: r.Kind, State: r.State, Model: r.Model,
			Mantra: r.Mantra, Parent: r.Parent, ContextTokens: r.ContextTokens, ContextLimit: r.ContextLimit,
			TTLMS: r.TTLMS, ExpiresAt: r.ExpiresAt, ReapedAt: r.ReapedAt, Name: r.Name, TargetAria: r.TargetAria})
	}
	return out, nil
}

// FollowForm follows one form's hub (figaro.follow): on receives every
// committed patch of it, as figaro pushes it (form.delta). Every follow of a
// Figaro shares ONE connection (conns.go, #100); on runs on its read loop and
// must not block. done closes when that connection drops or figaro closes the
// form; stop unfollows. It returns when ctx ends even if the daemon has not
// answered (review B2, N3).
func (f *Figaro) FollowForm(ctx context.Context, id string, on func(json.RawMessage)) (stop func(), done <-chan struct{}, err error) {
	if err := rpc.ValidateAriaRef(id); err != nil {
		return nil, nil, err
	}
	fc, err := f.followConn()
	if err != nil {
		return nil, nil, fmt.Errorf("follow %s: %w", id, err)
	}
	cli := fc.cli
	s := &sub{on: on, done: make(chan struct{})}
	k := fc.add(id, s)
	unfollow := func() {
		if !fc.remove(id, k) {
			return
		}
		raw, err := rpc.WithAria(nil, id)
		if err != nil {
			return
		}
		uctx, cancel := context.WithTimeout(context.Background(), followTimeout)
		defer cancel()
		_ = cli.Call(uctx, rpc.MethodUnfollow, raw, nil)
	}
	fctx, cancel := context.WithTimeout(ctx, followTimeout)
	defer cancel()
	raw, err := rpc.WithCaller(nil, rpc.CallerFromEnv(), rpc.CallerRefFromEnv())
	if err == nil {
		raw, err = rpc.WithAria(raw, id)
	}
	if err == nil {
		err = cli.Call(fctx, rpc.MethodFollow, raw, nil)
	}
	if err != nil {
		// A follow the daemon took after ctx ended is released at once.
		go unfollow()
		s.end()
		return nil, nil, fmt.Errorf("follow %s: %w", id, err)
	}
	return func() { unfollow(); s.end() }, s.done, nil
}

// followTimeout bounds a follow or unfollow call (the SDK's own bound).
const followTimeout = 10 * time.Second
