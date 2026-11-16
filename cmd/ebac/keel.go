package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/gluck/ebac/internal/figaro"
	"github.com/gluck/ebac/internal/form"
	"github.com/gluck/ebac/internal/model"
	"github.com/gluck/ebac/internal/source/keel"
	"github.com/gluck/ebac/internal/systemd"
)

// cmdAddKeel mints a keel-threads watch: role form, critic, optional seat, timer.
func cmdAddKeel(ctx context.Context, g globals, args []string) error {
	fs := newFlagSet("add-keel")
	name := fs.String("name", "", "critic name, e.g. keel-notes")
	repo := fs.String("repo", "", "keel repo, owner/name")
	paths := fs.String("paths", "", "comma-separated path globs (path.Match; dir/** for a subtree); empty = every path")
	aria := fs.String("aria", "", "seat cast into the critic's own role form")
	alert := fs.String("alert", "", "role to wake (@form) instead; its target-aria is resolved at every send")
	waiting := fs.String("waiting-on", "", "comma-separated authors whose answer wakes the seat; with --feed, exact nametags as /threads shows them (\"admin ⟩ admin\"), else name, account or alias")
	self := fs.String("self", "", "comma-separated authors that are the seat itself: never announced; with --feed, exact nametags")
	every := fs.Duration("every", 0, "poll interval (default 45s with --feed, each round long-polls up to 30s; 5m without)")
	feed := fs.Bool("feed", true, "read keel's event feed (GET /api/v1/r/<id>/events, long-poll); false diffs /threads every round")
	keelURL := fs.String("keel-url", "", "read keel over HTTPS at this base (https://...) instead of the unix door")
	tokenCmd := fs.String("token-cmd", "", "with --keel-url: the command that prints the bearer token, e.g. \"vault oauth get ebac\" (run without a shell)")
	threads, inbox, mirror := scopeFlags(fs)
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := model.ValidName(*name); err != nil {
		return err
	}
	ref := &model.KeelRef{Repo: strings.TrimSpace(*repo), Paths: splitList(*paths), WaitingOn: splitList(*waiting), Self: splitList(*self), AlertRole: *alert,
		Feed: *feed, URL: strings.TrimSpace(*keelURL), TokenCmd: strings.Fields(*tokenCmd)}
	if err := validTransport(ref); err != nil {
		return err
	}
	scope := model.KeelScope{Threads: strings.TrimSpace(*threads), Inbox: strings.TrimSpace(*inbox), Mirror: keel.ParseMirror(*mirror)}
	if err := keel.CheckScope(scope); err != nil {
		return err
	}
	interval, err := keelEvery(*every, ref.Feed)
	if err != nil {
		return err
	}
	if owner, nm, ok := strings.Cut(ref.Repo, "/"); !ok || owner == "" || nm == "" || strings.Contains(nm, "/") {
		return fmt.Errorf("--repo %q: want owner/name", ref.Repo)
	}
	if len(ref.WaitingOn) == 0 {
		return fmt.Errorf("--waiting-on is required")
	}
	if *aria != "" && *alert != "" {
		return fmt.Errorf("--aria and --alert are exclusive: one seat or role per critic")
	}
	if *alert != "" && !strings.HasPrefix(*alert, "@") {
		return fmt.Errorf("--alert %q: want a role form (@id)", *alert)
	}
	if *aria != "" {
		if err := model.ValidAriaID(*aria); err != nil {
			return fmt.Errorf("--aria: %w", err)
		}
	}
	st, err := form.NewStore(figaro.NewFigaro(g.figaro))
	if err != nil {
		return err
	}
	if _, err := st.LoadCritic(ctx, *name); err == nil {
		return fmt.Errorf("critic %q already exists", *name)
	}
	w := &model.Critic{Name: *name, Mode: model.ModeKeel, Source: "keel-threads", CreatedAt: time.Now().UTC(),
		FigaroSock: g.figaro, EverySec: int(interval.Seconds()), Keel: ref, Stop: model.StopConditions{}}
	formID, err := st.Fig.FormNew(ctx, "ebac-"+*name)
	if err != nil {
		return fmt.Errorf("mint role form: %w", err)
	}
	w.FormID = formID
	if err := st.SaveCritic(ctx, w); err != nil {
		return err
	}
	if err := st.SeedTrigger(ctx, w); err != nil {
		return fmt.Errorf("critic created (role %s), but %w", w.FormID, err)
	}
	if keys := keel.ScopeKeys(scope); len(keys) > 0 {
		if err := st.Commit(ctx, w.FormID, func(map[string]json.RawMessage, form.EbacState) (map[string]json.RawMessage, []string) {
			return keys, nil
		}); err != nil {
			return fmt.Errorf("critic created (role %s), but its scope: %w", w.FormID, err)
		}
	}
	if *aria != "" {
		if err := st.Fig.Cast(ctx, *aria, formID); err != nil {
			return fmt.Errorf("critic created (role %s), but casting %s failed: %w", formID, *aria, err)
		}
	}
	if err := systemd.EnableTimer(*name, interval); err != nil {
		return fmt.Errorf("critic created (role %s), but its timer: %w", formID, err)
	}
	via := "door " + keel.Socket()
	if ref.URL != "" {
		via = ref.URL
	}
	source := "threads"
	if ref.Feed {
		source = "feed"
	}
	fmt.Printf("keel watch %q: role %s, %s paths %q, waiting on %s, alert %s, every %s, %s via %s\n", *name, formID, ref.Repo,
		strings.Join(ref.Paths, ","), strings.Join(ref.WaitingOn, ","), w.AlertTarget(), interval, source, via)
	if !scope.IsZero() {
		fmt.Printf("  scope: %s (form keys %s, %s, %s; edit with ebac set or figaro set; a bad value keeps the last good one, see %s)\n",
			describeScope(scope), model.KeelThreadsScopeKey, model.KeelInboxScopeKey, model.KeelMirrorKey, model.KeelScopeErr)
	}
	return nil
}

// scopeHelp says what a partial scope costs (ebac-builder, 2026-11-16).
const scopeHelp = "; changed and last:N trade completeness for size: a seat that slept through a round sees only the latest round's rows, and its wake brief names the full view (the threads fetch)"

// scopeFlags are the keel scope flags of add-keel and set. Each shapes only
// what the form gets; wake decisions always see the full fetch.
func scopeFlags(fs *flag.FlagSet) (threads, inbox, mirror *string) {
	threads = fs.String("threads", "", "keel: rows of key threads: all (default) or changed (only threads with news in the latest round that had any)"+scopeHelp)
	inbox = fs.String("inbox", "", "keel: inbox items per round: all (default), heads (only a thread's first comment) or last:N (the N newest per thread)"+scopeHelp)
	mirror = fs.String("mirror", "", "keel: comma-separated keys and fields the form gets, KEY or KEY.FIELD of threads (path, line, resolved, n, last_by) and inbox (time, thread, path, line, quote, body, cut, fetch; kind, by, at are kept); an unnamed key is not written; empty = everything")
	return threads, inbox, mirror
}

func describeScope(s model.KeelScope) string {
	or := func(v, d string) string {
		if v == "" {
			return d
		}
		return v
	}
	return fmt.Sprintf("threads %s, inbox %s, mirror %s", or(s.Threads, "all"), or(s.Inbox, "all"), or(strings.Join(s.Mirror, ","), "everything"))
}

func keelEvery(every time.Duration, feed bool) (time.Duration, error) {
	switch {
	case every == 0 && feed:
		return keel.FeedEvery, nil
	case every == 0:
		return keel.ThreadsEvery, nil
	case every < 0:
		return 0, fmt.Errorf("--every %s: want a positive interval", every)
	case every < keel.MinEvery(feed):
		return 0, fmt.Errorf("--every %s: a feed round holds its request up to %s, so the next round must start after it; want at least %s", every, keel.FeedWait, keel.MinEvery(feed))
	}
	return every, nil
}

func validTransport(ref *model.KeelRef) error {
	switch {
	case ref.URL == "" && len(ref.TokenCmd) > 0:
		return fmt.Errorf("--token-cmd needs --keel-url")
	case ref.URL == "":
		return nil
	case !strings.HasPrefix(ref.URL, "https://"):
		return fmt.Errorf("--keel-url %q: want https://", ref.URL)
	case len(ref.TokenCmd) == 0:
		return fmt.Errorf("--keel-url needs --token-cmd")
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// overlayScope lays the given scope flags over a keel critic's current scope
// keys and validates the result: the keys to set, the keys to unset (a flag
// given empty clears its key) and the scope in force after.
func overlayScope(cur map[string]json.RawMessage, given map[string]bool, vals map[string]string) (map[string]json.RawMessage, []string, model.KeelScope, error) {
	spec, err := keel.ScopeFromKeys(cur)
	if err != nil {
		spec = model.KeelScope{} // every broken key is overwritten or kept broken below
	}
	keyOf := map[string]string{"threads": model.KeelThreadsScopeKey, "inbox": model.KeelInboxScopeKey, "mirror": model.KeelMirrorKey}
	set, unset := map[string]json.RawMessage{}, []string{}
	for _, f := range []string{"threads", "inbox", "mirror"} {
		if !given[f] {
			continue
		}
		v := strings.TrimSpace(vals[f])
		switch f {
		case "threads":
			spec.Threads = v
		case "inbox":
			spec.Inbox = v
		case "mirror":
			spec.Mirror = keel.ParseMirror(v)
		}
		if v == "" {
			unset = append(unset, keyOf[f])
		}
	}
	if err := keel.CheckScope(spec); err != nil {
		return nil, nil, spec, err
	}
	for k, v := range keel.ScopeKeys(spec) {
		for f, key := range keyOf {
			if key == k && given[f] {
				set[k] = v
			}
		}
	}
	return set, unset, spec, nil
}
