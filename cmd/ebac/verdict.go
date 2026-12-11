package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/identity"
	"github.com/jack-work/ebac/internal/poll"
	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"github.com/jack-work/ebac/sdk/model"
)

func cmdVerdict(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("verdict", flag.ExitOnError)
	name := fs.String("critic", "", "keel critic with a review key")
	role := fs.String("role", "", "the reviewer role the caller holds")
	verdict := fs.String("verdict", "", "pass | changes | comment")
	note := fs.String("note", "", "optional one-line note")
	rev := fs.String("rev", "", "the head sha you reviewed (must be the review ref's current head on keel)")
	_ = fs.Parse(args)
	switch *verdict {
	case "pass", "changes", "comment":
	default:
		return fmt.Errorf("--verdict %q: want pass, changes or comment", *verdict)
	}
	if g.caller == "" {
		return fmt.Errorf("refused: no caller aria (run ebac from a figaro seat: the wrapper passes FIGARO_ARIA as --caller)")
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	w, err := st.LoadCritic(ctx, *name)
	if err != nil {
		return err
	}
	if w.Mode != model.ModeKeel || w.Keel == nil {
		return fmt.Errorf("refused: %s is not a keel critic", *name)
	}
	f, err := st.ReadForm(ctx, w.FormID)
	if err != nil {
		return err
	}
	var cfg model.KeelReviewConfig
	if err := json.Unmarshal(f.Keys[keelcfg.ReviewKey], &cfg); err != nil || cfg.Doc == "" {
		return fmt.Errorf("refused: %s has no review configured (ebac review)", *name)
	}
	key, err := identity.LoadKey(identity.KeyPath(), true)
	if err != nil {
		return err
	}
	if !identity.Verify(key, cfg.Stamp, model.KeelConfigStampFields(w.FormID, w.Name, w.Keel.Repo, cfg)...) {
		return fmt.Errorf("refused: %s's review key was not written by ebac review (or was edited since)", *name)
	}
	runner, err := newRunner(g)
	if err != nil {
		return err
	}
	p := &poll.Poller{Store: st, Fig: st.Fig, Out: roundOut(io.Discard), Plugins: runner}
	d, err := p.Directory(ctx)
	if err != nil {
		return fmt.Errorf("role check: %w", err)
	}
	v, err := newVerdict(ctx, p, d, w, cfg, g.caller, *role, *rev, *verdict, *note, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	v.Stamp = identity.Stamp(key, model.KeelVerdictStampFields(w.FormID, w.Name, *role, v)...)
	err = st.Commit(ctx, w.FormID, func(cur map[string]json.RawMessage, _ form.EbacState) (map[string]json.RawMessage, []string) {
		all := map[string]json.RawMessage{}
		_ = json.Unmarshal(cur[keelcfg.VerdictKey], &all)
		all[*role] = model.MustJSON(v)
		return map[string]json.RawMessage{keelcfg.VerdictKey: model.MustJSON(all)}, nil
	})
	if err != nil {
		return err
	}
	fmt.Printf("verdict %s by %s (%s) on %s, %s at %s: recorded; review_state updates on the next round\n", *verdict, *role, g.caller[:8], cfg.Doc, cfg.Ref, v.Rev[:min(9, len(v.Rev))])
	return nil
}

type headReader interface {
	RefHead(ctx context.Context, w *model.Critic, ref, doc string) (string, error)
}

func newVerdict(ctx context.Context, heads headReader, d identity.Directory, w *model.Critic, cfg model.KeelReviewConfig,
	caller, role, rev, verdict, note, at string) (model.KeelVerdict, error) {
	var current string
	if cfg.Ref != "" {
		var err error
		if current, err = heads.RefHead(ctx, w, cfg.Ref, cfg.Doc); err != nil {
			return model.KeelVerdict{}, fmt.Errorf("refused: the head of %s could not be read from keel: %w", cfg.Ref, err)
		}
	}
	roleForm, err := verdictGuard(d, caller, role, rev, current, cfg)
	if err != nil {
		return model.KeelVerdict{}, err
	}
	return model.KeelVerdict{Verdict: verdict, Ref: cfg.Ref, Rev: current, At: at, ByAria: caller, Note: note,
		Repo: w.Keel.Repo, Doc: cfg.Doc, RoleForm: roleForm}, nil
}

func newReview(ctx context.Context, heads headReader, d identity.Directory, w *model.Critic,
	caller, doc, ref, author string, reviewers []string, at string) (model.KeelReviewConfig, error) {
	if err := reviewGuard(d, caller, author, ref, doc, reviewers); err != nil {
		return model.KeelReviewConfig{}, err
	}
	head, err := heads.RefHead(ctx, w, ref, doc)
	if err != nil {
		return model.KeelReviewConfig{}, fmt.Errorf("refused: the head of %s could not be read from keel: %w", ref, err)
	}
	return model.KeelReviewConfig{Doc: doc, Ref: ref, Head: head, Reviewers: reviewers, AuthorRole: author, ByAria: caller, At: at}, nil
}

func verdictGuard(d identity.Directory, caller, role, rev, current string, cfg model.KeelReviewConfig) (roleForm string, err error) {
	if caller == "" {
		return "", fmt.Errorf("refused: no caller aria (run ebac from a figaro seat: the wrapper passes FIGARO_ARIA as --caller)")
	}
	if cfg.Ref == "" {
		return "", fmt.Errorf("refused: the review names no ref (it predates reviews bound to a change): re-run ebac review --ref")
	}
	if !contains(cfg.Reviewers, role) {
		return "", fmt.Errorf("refused: %s is not a reviewer of this review (%v)", role, cfg.Reviewers)
	}
	if current == "" {
		return "", fmt.Errorf("refused: keel has no head for %s yet", cfg.Ref)
	}
	if rev != current {
		return "", fmt.Errorf("refused: --rev %q is not the head of %s, %s: review that head and retry", rev, cfg.Ref, current)
	}
	roleForm, ok, why := d.MayVerdict(caller, role)
	if !ok {
		return "", fmt.Errorf("refused: %s", why)
	}
	af, why := d.Resolve(cfg.AuthorRole)
	if why != "" {
		return "", fmt.Errorf("refused: author role: %s", why)
	}
	if ok, why := d.Independent(caller, d.Holder[af]); !ok {
		return "", fmt.Errorf("refused: %s", why)
	}
	return roleForm, nil
}

func reviewGuard(d identity.Directory, caller, author, ref, doc string, reviewers []string) error {
	if caller == "" {
		return fmt.Errorf("refused: no caller aria (run ebac from a figaro seat: the wrapper passes FIGARO_ARIA as --caller)")
	}
	if err := model.KeelReviewRefOK(ref); err != nil {
		return fmt.Errorf("refused: --%w", err)
	}
	if err := model.KeelDocOK(doc); err != nil {
		return fmt.Errorf("refused: --%w", err)
	}
	if len(reviewers) == 0 || author == "" {
		return fmt.Errorf("refused: --reviewers and --author-role are required")
	}
	if _, ok, why := d.MayPost(caller, author); !ok {
		return fmt.Errorf("refused: only the author role's holder (or a fork of it) sets its review: %s", why)
	}
	for _, r := range reviewers {
		if _, why := d.Resolve(r); why != "" {
			return fmt.Errorf("refused: %s", why)
		}
	}
	if contains(reviewers, author) {
		return fmt.Errorf("refused: the author role %s cannot be a reviewer", author)
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func cmdReview(ctx context.Context, g globals, args []string) error {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	name := fs.String("critic", "", "keel critic")
	doc := fs.String("doc", "", "the reviewed path in the critic's repo")
	ref := fs.String("ref", "", "the change's ref, refs/heads/<name>, refs/scratch/<name> or refs/dev/<name> (required)")
	reviewers := fs.String("reviewers", "", "comma-separated reviewer roles (required)")
	author := fs.String("author-role", "", "the doc's author role: its holder and forks may not record verdicts (required)")
	_ = fs.Parse(args)
	if g.caller == "" {
		return fmt.Errorf("refused: no caller aria (run ebac from a figaro seat: the wrapper passes FIGARO_ARIA as --caller)")
	}
	rs := splitList(*reviewers)
	if *doc == "" || *ref == "" || len(rs) == 0 || *author == "" {
		return fmt.Errorf("--doc, --ref, --reviewers and --author-role are required")
	}
	if strings.ContainsFunc(*doc, unicode.IsControl) {
		return fmt.Errorf("--doc %q holds a control character: refused", *doc)
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	w, err := st.LoadCritic(ctx, *name)
	if err != nil {
		return err
	}
	if w.Mode != model.ModeKeel || w.Keel == nil || !model.KeelPathMatches(*doc, w.Keel.Paths) {
		return fmt.Errorf("refused: %s is not a keel critic over %s", *name, *doc)
	}
	runner, err := newRunner(g)
	if err != nil {
		return err
	}
	p := &poll.Poller{Store: st, Fig: st.Fig, Out: roundOut(io.Discard), Plugins: runner}
	d, err := p.Directory(ctx)
	if err != nil {
		return fmt.Errorf("role check: %w", err)
	}
	cfg, err := newReview(ctx, p, d, w, g.caller, *doc, *ref, *author, rs, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	key, err := identity.LoadKey(identity.KeyPath(), true)
	if err != nil {
		return err
	}
	cfg.Stamp = identity.Stamp(key, model.KeelConfigStampFields(w.FormID, w.Name, w.Keel.Repo, cfg)...)
	if err := st.Commit(ctx, w.FormID, func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string) {
		return map[string]json.RawMessage{keelcfg.ReviewKey: model.MustJSON(cfg)}, nil
	}); err != nil {
		return err
	}
	fmt.Printf("review of %s on %s, %s at %s: reviewers %v, author %s (stamped)\n", *doc, *name, *ref, cfg.Head[:min(9, len(cfg.Head))], rs, *author)
	return nil
}
