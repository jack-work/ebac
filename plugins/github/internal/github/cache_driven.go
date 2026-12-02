package github

import (
	"context"
	"slices"
	"time"

	"github.com/gluck/ebac/sdk/forge"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// RetryWoken is how long after a failed read a woken PR is read again.
const RetryWoken = 2 * time.Minute

// wokenPRs are a cache-driven critic's woken PRs (#107): ebacd woke it for
// each PR whose GitHub-cache entity moved. A woken PR it does not hold joins
// it (ebacd wakes it only for a PR it takes: model.Critic.CacheTakes). nil:
// an ordinary round (the catch-up when ebacd starts, or a manual poll).
func wokenPRs(w *model.Critic, keys []string, rep *plugin.Reply) map[model.PRKey]bool {
	if !w.CacheDriven() || len(keys) == 0 {
		return nil
	}
	out := map[model.PRKey]bool{}
	added := 0
	for _, k := range keys {
		ref, err := model.ParsePRRef(k)
		if err != nil {
			rep.Logf("%s: wake key %q is not a PR: %v", w.Name, k, err)
			continue
		}
		if slices.Contains(w.Runtime.GoneRetired, string(ref.Key())) {
			continue // retired as gone: never taken back (r2 B1)
		}
		if w.AddPR(ref) {
			added++
		}
		out[ref.Key()] = true
	}
	if added > 0 {
		rep.Logf("%s: %d PR(s) joined from %s", w.Name, added, w.Cache)
	}
	return out
}

// readSome reads the woken PRs, plus any PR the critic has never read; every
// other PR carries its previous state (#107: a cache-driven critic reads only
// what moved). woken nil reads them all (read).
func readSome(ctx context.Context, gh *forge.GH, w *model.Critic, prev *model.Snapshot, woken map[model.PRKey]bool, rep *plugin.Reply) ([]*model.PRState, []error) {
	if woken == nil {
		return read(ctx, gh, w, prev, rep)
	}
	sts := make([]*model.PRState, len(w.PRs))
	errs := make([]error, len(w.PRs))
	var ask []model.PRRef
	var at []int
	for i, ref := range w.PRs {
		var old *model.PRState
		if prev != nil {
			old = prev.PRs[ref.Key()]
		}
		if woken[ref.Key()] || old == nil {
			ask = append(ask, ref)
			at = append(at, i)
			continue
		}
		sts[i] = old
	}
	if len(ask) == 0 {
		return sts, errs
	}
	got, gerrs := gh.FetchPRs(ctx, ask)
	for j, i := range at {
		sts[i], errs[i] = got[j], gerrs[j]
		if gerrs[j] != nil && (!prGone.MatchString(gerrs[j].Error()) || w.Runtime.GoneStreak[string(ask[j].Key())]+1 < prGoneAfter) {
			// A woken PR that failed to read is woken again one cache tick
			// later (review I1): nothing else would read it. A GONE one only
			// until this round's failure retires it (r3 B1: no cadence would
			// bring it back to reach prGoneAfter; r2 B1: none after).
			if rep.Rewake == nil {
				rep.Rewake = map[string]string{}
			}
			rep.Rewake[string(ask[j].Key())] = clock().Add(RetryWoken).UTC().Format(time.RFC3339Nano)
		}
	}
	rep.Logf("%s: read %d of %d PR(s) (woken by %s)", w.Name, len(ask), len(w.PRs), w.Cache)
	return sts, errs
}
