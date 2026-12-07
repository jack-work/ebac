package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jack-work/ebac/plugins/github/internal/ghcache"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

// A view critic (model.Critic.View) builds its PR states from the GitHub
// cache's entity forms, which the core hands it (Request.Owned, by cache
// child key, each with the gh key), and asks the forge nothing.
//
// The cache's gh holds less than a forge read. What a view state cannot fill
// as the forge would, field by field (the cutover gate's fixture diff pins
// exactly this list; a field leaves it only when the cache gains it):
//   - reviews: the newest 30 by GitHub's id, COMMENTED included, each body's
//     first ghcache.ReviewHead bytes with the WHOLE body's digest (an edit is
//     seen). A form without the review list (written before it existed, or
//     trimmed to fit) gives one review per login instead: its newest decisive
//     one, id "cache:<login>@<submitted at>", no body;
//   - logins are lower case (author, comment and review authors);
//   - is_bot is judged by the login alone (no __typename);
//   - threads carry no line and no is_outdated; a thread keeps its newest 3
//     comments plus ours, so a long thread's opener may be absent;
//   - conversation comments: the newest 30;
//   - pending (unsubmitted) reviews: ours, as the form's pending (none on a
//     form without it); no comment is marked PENDING;
//   - a body the cache cut is digested as cut;
//   - resolved threads the cache's size trim cut (threads_resolved_cut): the
//     PR reads incomplete, so no thread of it is ever inferred deleted, and a
//     cut thread that is reopened reads as a new thread, not an unresolve;
//   - a thread longer than its whole read (partial): our replies past it;
//   - a bot verdict stamped under a person is found by timing only (the
//     forge also reads the body's marker).
//
// An OPEN PR the cache stops holding (no rule matches it any longer, or its
// form was retired) is ALARMed "not in cache" every round, never read and
// never retired: the operator drops the PR from the critic, or turns the
// view off (ebac critic <name> --view=false) to let the forge read retire it.

// The review sources a view state's Reviews come from (PRState.ReviewSource):
// each names and windows reviews differently, so a change between rounds is
// re-baselined, never diffed.
const (
	ReviewsList         = "cache-list"          // the review list, plus each verdict past it
	ReviewsVerdicts     = "cache-verdicts"      // each login's newest decisive verdict, by GitHub's id
	ReviewsVerdictsNoID = "cache-verdicts-noid" // the same, from a form before review ids: cache:<login>@<at>
)

// CutMark ends a review body the cache cut, as delivered to the seat.
const CutMark = " [cut]"

// errNotInCache: the cache holds no live entity form for the PR. The view
// never falls back to the forge.
var errNotInCache = errors.New("not in cache")

// viewRead builds every PR's state from the cache, with no forge call. A PR
// the cache does not hold fails alone (errNotInCache: the scan is partial and
// the round says ALARM), unless it had ended (closed or merged) when last
// seen: the cache lets ended PRs go, so it carries its previous state until
// the critic's own grace prunes it. carried[i] says PR i was not built this
// round.
func viewRead(w *model.Critic, owned map[string]map[string]json.RawMessage, prev *model.Snapshot, rep *plugin.Reply) (sts []*model.PRState, errs []error, carried []bool) {
	sts = make([]*model.PRState, len(w.PRs))
	errs = make([]error, len(w.PRs))
	carried = make([]bool, len(w.PRs))
	var missing []string
	for i, ref := range w.PRs {
		key := model.GHCachePRKey(ref.Owner+"/"+ref.Repo, ref.Number)
		raw, ok := owned[key]["gh"]
		if !ok {
			if old := prevOf(prev, ref); old != nil && old.Closed() {
				sts[i], carried[i] = old, true
				continue
			}
			errs[i] = fmt.Errorf("%w %s (no live entity form %s)", errNotInCache, w.Cache, key)
			missing = append(missing, string(ref.Key()))
			continue
		}
		sts[i], errs[i] = stateFromCache(ref, raw)
	}
	if len(missing) > 0 {
		rep.Logf("%s: ALARM %d PR(s) not in cache %s, never read from the forge: %s", w.Name, len(missing), w.Cache, strings.Join(missing, ", "))
	}
	rep.Logf("%s: view of %s: %d PR(s), 0 forge reads", w.Name, w.Cache, len(w.PRs))
	return sts, errs, carried
}

// stateFromCache is ref's state built from its cache entity form's gh. An
// entity that is not ref (an issue, another number, another repository)
// is an error, never a state.
func stateFromCache(ref model.PRRef, raw json.RawMessage) (*model.PRState, error) {
	var g ghcache.GH
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, fmt.Errorf("cache gh of %s: %w", ref.Key(), err)
	}
	if g.Kind != ghcache.KindPR {
		return nil, fmt.Errorf("cache entity of %s is kind %q, not %q", ref.Key(), g.Kind, ghcache.KindPR)
	}
	path := strings.ToLower(fmt.Sprintf("/%s/%s/pull/%d", ref.Owner, ref.Repo, ref.Number))
	if g.Number != ref.Number || !strings.HasSuffix(strings.ToLower(g.URL), path) {
		return nil, fmt.Errorf("cache entity is %s (number %d), not %s", g.URL, g.Number, ref.Key())
	}
	st := &model.PRState{
		Key: ref.Key(), Owner: ref.Owner, Repo: ref.Repo, Number: ref.Number,
		URL: g.URL, Title: g.Title, Author: g.Author, State: g.State, IsDraft: g.Draft,
		HeadSHA: g.Head, BaseRef: g.Base, UpdatedAt: g.UpdatedAt, ReviewDecision: g.ReviewDecision,
		Threads: map[string]*model.Thread{}, Reviews: map[string]*model.Review{}, Comments: map[string]*model.Comment{},
		// Every thread is on the form: no thread may be inferred gone otherwise.
		Complete:  len(g.Threads) >= g.ThreadsTotal,
		FromCache: true,
	}
	for id, t := range g.Threads {
		st.Threads[id] = &model.Thread{ID: id, Path: t.Path, IsResolved: t.Resolved, Comments: cacheComments(t.Comments)}
	}
	st.ReviewSource = ReviewsVerdicts
	if g.ReviewList != nil {
		// Every review the cache read, by GitHub's own id (COMMENTED included).
		st.ReviewSource = ReviewsList
		for id, r := range *g.ReviewList {
			body := r.Body
			if r.Cut {
				body += CutMark // the seat must not read a cut body as whole
			}
			st.Reviews[id] = &model.Review{ID: id, Author: r.Login, IsBot: forge.IsBotLogin(r.Login), State: r.State,
				SubmittedAt: r.At, Body: body, Digest: r.Digest}
		}
	}
	// Each login's newest decisive verdict, however old: the list holds only the newest 30 reviews, and a standing
	// CHANGES_REQUESTED past them still blocks. Without the list (a form from before it, or one trimmed to fit) the
	// verdicts are all there is.
	for who, r := range g.Reviews {
		id := r.ID
		if id == "" {
			id = "cache:" + who + "@" + r.At // a form from before review ids were read
			st.ReviewSource = ReviewsVerdictsNoID
		}
		if _, ok := st.Reviews[id]; ok {
			continue
		}
		st.Reviews[id] = &model.Review{ID: id, Author: who, IsBot: forge.IsBotLogin(who), State: r.State, SubmittedAt: r.At}
	}
	forge.MarkStamped(st.Reviews)
	if g.Pending != nil {
		for _, p := range *g.Pending {
			st.Pending = append(st.Pending, model.PendingReview{ID: p.ID, DatabaseID: p.DatabaseID, Author: p.Author,
				CreatedAt: p.CreatedAt, Comments: p.Comments})
		}
	}
	for _, c := range cacheComments(g.Comments) {
		st.Comments[c.ID] = c
	}
	return st, nil
}

// cacheComments are cached comments in the order they were written (created,
// then node id).
func cacheComments(cs map[string]ghcache.CachedComment) []*model.Comment {
	out := make([]*model.Comment, 0, len(cs))
	for id, c := range cs {
		at := c.CreatedAt
		if at == "" {
			at = c.UpdatedAt
		}
		m := &model.Comment{ID: id, Author: c.Author, IsBot: forge.IsBotLogin(c.Author), Body: c.Body,
			CreatedAt: at, UpdatedAt: c.UpdatedAt, URL: c.URL}
		m.ComputeDigest()
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// rebaseline is prev with every PR whose source changed since (forge to
// cache or back) marked NoDetail: the two sources name reviews differently
// and keep different comment windows, so the differ re-baselines that PR
// instead of reporting each review as new. prev itself is not changed.
func rebaseline(prev, next *model.Snapshot) *model.Snapshot {
	if prev == nil {
		return nil
	}
	var out *model.Snapshot
	for k, np := range next.PRs {
		pp := prev.PRs[k]
		if pp == nil || pp.FromCache == np.FromCache && pp.ReviewSource == np.ReviewSource {
			continue
		}
		if out == nil {
			c := *prev
			c.PRs = make(map[model.PRKey]*model.PRState, len(prev.PRs))
			for pk, pv := range prev.PRs {
				c.PRs[pk] = pv
			}
			out = &c
		}
		cp := *pp
		if pp.FromCache != np.FromCache {
			cp.NoDetail = true
			// Pending reviews are not compared across the switch either: a source
			// that cannot see one must not report it submitted (or opened anew).
			cp.Pending = np.Pending
		} else {
			// Only the review source changed (the list trimmed away or gained, or
			// review ids first read): the reviews are taken as they now stand,
			// everything else is still diffed.
			cp.Reviews = np.Reviews
		}
		out.PRs[k] = &cp
	}
	if out == nil {
		return prev
	}
	return out
}
