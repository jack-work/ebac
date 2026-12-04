package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gluck/ebac/sdk/model"
	"github.com/gluck/ebac/sdk/plugin"
)

// A view critic (model.Critic.View) builds its PR states from the GitHub
// cache's entity forms, which the core hands it (Request.Owned, by cache
// child key, each with the gh key), and asks the forge nothing.
//
// The cache's gh holds less than a forge read. What a view state cannot fill
// as the forge would, field by field (the cutover gate's fixture diff pins
// exactly this list; a field leaves it only when the cache gains it):
//   - reviews: one per login, its newest APPROVED, CHANGES_REQUESTED or
//     DISMISSED review (no COMMENTED review); the id is "cache:<login>@<submitted
//     at>", not GitHub's; no body, so no edit of a review body is seen;
//   - logins are lower case (author, comment and review authors);
//   - is_bot is judged by the login alone (no __typename);
//   - threads carry no line and no is_outdated; a thread keeps its newest 3
//     comments plus ours, so a long thread's opener may be absent;
//   - conversation comments: the newest 30;
//   - no pending (unsubmitted) reviews, and no comment marked PENDING;
//   - a body the cache cut is digested as cut.

// errNotInCache: the cache holds no live entity form for the PR.
var errNotInCache = errors.New("not in cache")

// viewRead: red scaffolding (the view is not built yet).
func viewRead(w *model.Critic, owned map[string]map[string]json.RawMessage, prev *model.Snapshot, rep *plugin.Reply) (sts []*model.PRState, errs []error, carried []bool) {
	return nil, nil, nil
}

// stateFromCache: red scaffolding.
func stateFromCache(ref model.PRRef, raw json.RawMessage) (*model.PRState, error) {
	return nil, fmt.Errorf("%s: %w (the view is not built)", ref.Key(), errNotInCache)
}

// rebaseline: red scaffolding (prev unchanged).
func rebaseline(prev, next *model.Snapshot) *model.Snapshot { return prev }
