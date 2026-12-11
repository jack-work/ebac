package poll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// Directory reads what identity needs, once per round or command (pollRound
// resets it), from ONE listing: every live form by name with its
// target-aria, every listed aria's parent (reaped ones too, so a chain walks
// through them), and which arias are reaped. The roster form
// is never read (it is a plain, editable form key). Any read failure fails
// the whole read: no check runs on a partial directory.
func (p *Poller) Directory(ctx context.Context) (identity.Directory, error) {
	if p.dir != nil {
		return *p.dir, nil
	}
	arias, err := p.Fig.ListArias(ctx)
	if err != nil {
		return identity.Directory{}, fmt.Errorf("list arias: %w", err)
	}
	if len(arias) == 0 {
		return identity.Directory{}, fmt.Errorf("list arias: empty listing")
	}
	d := BuildDirectory(arias)
	p.dir = &d
	return d, nil
}

// BuildDirectory is the directory of one listing.
func BuildDirectory(arias []model.Aria) identity.Directory {
	d := identity.Directory{Forms: map[string][]string{}, Holder: map[string]string{}, Parent: map[string]string{},
		Reaped: map[string]bool{}}
	for _, a := range arias {
		if a.ReapedAt > 0 {
			d.Reaped[a.ID] = true
			if a.Kind == "form" {
				continue // a reaped form is no role
			}
		}
		switch a.Kind {
		case "", "conversation":
			d.Parent[a.ID] = a.Parent
		case "form":
			id := a.ID
			if !strings.HasPrefix(id, "@") {
				id = "@" + id
			}
			d.Holder[id] = a.TargetAria
			if a.Name != "" && !strings.Contains(a.Name, "~") {
				d.Forms[a.Name] = append(d.Forms[a.Name], id)
			}
		}
	}
	return d
}

// PostCheck: may caller post for role (holder or a live fork)? form is the
// role form resolved; why the refusal; err a read failure (transient: retry).
func (p *Poller) PostCheck(ctx context.Context, caller, role string) (form, why string, err error) {
	d, err := p.Directory(ctx)
	if err != nil {
		return "", "", err
	}
	form, ok, why := d.MayPost(caller, role)
	if ok {
		why = ""
	}
	return form, why, nil
}

// withReviewCheck is the critic's read keys plus, for a keel review, the
// core's verification (model.KeelReviewCheck under review_check): the review
// key's stamp, and per named reviewer whether its verdict counts. The plugin
// never reads the stamp key. Any failure (no key, a figaro read error) gives
// a check where nothing is valid: the review fails closed.
func (p *Poller) withReviewCheck(ctx context.Context, w *model.Critic, seat string) map[string]json.RawMessage {
	in := reviewReads{
		Seat: seat,
		Key: func() ([]byte, error) { return identity.LoadKey(identity.KeyPath(), false) },
		Dir: func() (identity.Directory, error) { return p.Directory(ctx) },
	}
	if w.SourceName() == "keel-threads" && w.Keel != nil && w.Keel.ReviewOf != "" {
		in.Linked, in.LoadErr = p.Store.LoadCritic(ctx, w.Keel.ReviewOf)
	}
	out := reviewKeys(w, in)
	for _, l := range out.Logs {
		fmt.Fprintln(p.Out, l)
	}
	// No key yet is normal until the first ebac review makes one: say so
	// once per process, not every round. Any other failure every time.
	if err := out.KeyErr; err != nil && (!errors.Is(err, os.ErrNotExist) || !stampKeyMissingLogged.Swap(true)) {
		fmt.Fprintf(p.Out, "%s: review check: %v\n", out.Source, err)
	}
	return out.Keys
}

type reviewReads struct {
	Seat    string
	Linked  *model.Critic
	LoadErr error
	Key     func() ([]byte, error)
	Dir     func() (identity.Directory, error)
}

type reviewKeysOut struct {
	Keys   map[string]json.RawMessage
	Logs   []string
	Source string
	KeyErr error
}

func reviewKeys(w *model.Critic, in reviewReads) reviewKeysOut {
	if w.SourceName() != "keel-threads" || w.Keel == nil {
		return reviewKeysOut{Keys: w.Reads}
	}
	var out reviewKeysOut
	src := w
	if of := w.Keel.ReviewOf; of != "" {
		var why string
		if src, why = ReviewSource(w, in.Linked, in.LoadErr, in.Seat, in.Dir); why != "" {
			out.Logs = append(out.Logs, fmt.Sprintf("%s: review_of %s: %s", w.Name, of, why))
			out.Keys = map[string]json.RawMessage{model.KeelReviewCheckKey: model.MustJSON(model.KeelReviewCheck{Link: why})}
		}
	}
	if src == w && len(w.Reads["review"]) == 0 {
		out.Keys = w.Reads
		return out
	}
	if out.Keys == nil {
		out.Keys = make(map[string]json.RawMessage, len(w.Reads)+1)
	}
	for k, v := range w.Reads {
		if k != "review" && k != "verdict" {
			out.Keys[k] = v
		}
	}
	if src == nil || len(src.Reads["review"]) == 0 {
		return out
	}
	out.Keys["review"] = src.Reads["review"]
	if v := src.Reads["verdict"]; len(v) > 0 {
		out.Keys["verdict"] = v
	}
	out.Source = src.Name
	var chk model.KeelReviewCheck
	chk, out.KeyErr = reviewCheck(src, src.Reads["review"], src.Reads["verdict"], in.Key, in.Dir, in.Seat)
	out.Keys[model.KeelReviewCheckKey] = model.MustJSON(chk)
	return out
}

func ReviewSource(w, linked *model.Critic, loadErr error, seat string, dir func() (identity.Directory, error)) (*model.Critic, string) {
	if w.Keel == nil || w.Keel.ReviewOf == "" {
		return w, ""
	}
	switch {
	case w.Keel.ReviewOf == w.Name:
		return nil, "names the critic itself"
	case loadErr != nil:
		return nil, loadErr.Error()
	case linked == nil || linked.SourceName() != "keel-threads" || linked.Keel == nil:
		return nil, "not a keel critic"
	case linked.Keel.Repo != w.Keel.Repo:
		return nil, "watches " + linked.Keel.Repo + ", not " + w.Keel.Repo
	case linked.Keel.ReviewOf != "":
		return nil, "is itself a reviewer-side critic (review_of " + linked.Keel.ReviewOf + ")"
	}
	var cfg model.KeelReviewConfig
	if raw := linked.Reads["review"]; len(raw) == 0 || json.Unmarshal(raw, &cfg) != nil || len(cfg.Reviewers) == 0 {
		return linked, ""
	}
	if seat == "" {
		return nil, "the critic has no seat"
	}
	d, err := dir()
	if err != nil {
		return nil, "role check: " + err.Error()
	}
	names := make([]string, len(cfg.Reviewers))
	for i, role := range cfg.Reviewers {
		if _, ok, _ := d.MayVerdict(seat, role); ok {
			return linked, ""
		}
		names[i] = model.FirstLine(role)
	}
	return nil, fmt.Sprintf("its seat holds none of %s's reviewer roles (%s)", linked.Name, strings.Join(names, ", "))
}

// stampKeyMissingLogged: the missing stamp key was reported once this process.
var stampKeyMissingLogged atomic.Bool

func reviewCheck(w *model.Critic, rawCfg, rawVerdicts json.RawMessage, loadKey func() ([]byte, error),
	dir func() (identity.Directory, error), seat string) (model.KeelReviewCheck, error) {
	var chk model.KeelReviewCheck
	var cfg model.KeelReviewConfig
	if json.Unmarshal(rawCfg, &cfg) != nil {
		return chk, nil
	}
	key, err := loadKey()
	if err != nil {
		return chk, err
	}
	chk.Config = identity.Verify(key, cfg.Stamp, model.KeelConfigStampFields(w.FormID, w.Name, w.Keel.Repo, cfg)...)
	chk.Roles = map[string]model.KeelRoleCheck{}
	verdicts := map[string]json.RawMessage{}
	_ = json.Unmarshal(rawVerdicts, &verdicts)
	d, derr := dir()
	for _, role := range cfg.Reviewers {
		chk.Roles[role] = checkVerdict(key, w, cfg, role, verdicts[role], d, derr)
		if _, ok, _ := d.MayVerdict(seat, role); ok && derr == nil && seat != "" {
			chk.SeatHolds = append(chk.SeatHolds, role)
		}
	}
	return chk, nil
}

// checkVerdict says whether one reviewer's verdict counts now.
func checkVerdict(key []byte, w *model.Critic, cfg model.KeelReviewConfig, role string, raw json.RawMessage,
	d identity.Directory, derr error) model.KeelRoleCheck {
	if len(raw) == 0 {
		return model.KeelRoleCheck{Why: "no verdict"}
	}
	var v model.KeelVerdict
	if json.Unmarshal(raw, &v) != nil {
		return model.KeelRoleCheck{Why: "unreadable verdict"}
	}
	if !identity.Verify(key, v.Stamp, model.KeelVerdictStampFields(w.FormID, w.Name, role, v)...) {
		return model.KeelRoleCheck{Why: "unstamped or edited"}
	}
	if v.Repo != w.Keel.Repo || v.Doc != cfg.Doc {
		return model.KeelRoleCheck{Why: "stamped for another repo or doc"}
	}
	if derr != nil {
		return model.KeelRoleCheck{Why: "role check: " + derr.Error()}
	}
	form, why := d.Resolve(role)
	switch {
	case why != "":
		return model.KeelRoleCheck{Why: why}
	case v.RoleForm != form:
		return model.KeelRoleCheck{Why: "stamped for role form " + v.RoleForm + ", the role is now " + form}
	case v.ByAria != d.Holder[form]:
		return model.KeelRoleCheck{Why: "recorded by " + v.ByAria + ", the role is now held by " + d.Holder[form] + ": re-verdict"}
	}
	return model.KeelRoleCheck{Valid: true}
}

// DocRev asks the critic's plugin (keel: OpDocRev) for the newest commit on
// the repo's default branch touching doc; the core holds no keel client.
func (p *Poller) DocRev(ctx context.Context, w *model.Critic, doc string) (string, error) {
	rep, err := p.call(ctx, w, plugin.Request{Op: plugin.OpDocRev, Doc: doc})
	if err != nil {
		return "", err
	}
	return rep.Rev, nil
}
