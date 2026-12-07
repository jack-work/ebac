package ghcache

import (
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	praxisstd "github.com/jack-work/ebac/internal/praxis"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/plugin"
)

func RootsKey(repo string) string { return repoKey(repo) + "-roots" }

type RootRow struct {
	Form      string `json:"form"`
	Topic     string `json:"topic"`
	Status    string `json:"status"`
	UpdatedAt string `json:"updated_at"`
}

func entityMax(p Pass) int {
	return min(maxForms(p.Config), MaxMax-len(rootsKeys(p)))
}

func heldEntities(p Pass) int {
	n := len(p.Children)
	for k := range rootsKeys(p) {
		if _, held := p.Children[k]; held {
			n--
		}
	}
	return n
}

func isIssueKeyOf(k, repo string) bool {
	rest, ok := strings.CutPrefix(k, repoKey(repo)+"-issue-")
	n, err := strconv.Atoi(rest)
	return ok && err == nil && n > 0 && strconv.Itoa(n) == rest
}

func rootsKeys(p Pass) map[string]string {
	out := map[string]string{}
	if p.Config == nil {
		return out
	}
	for _, repo := range p.Config.Repos {
		_, held := p.Children[RootsKey(repo)]
		issues, zero := false, false
		for k := range p.Children {
			if isIssueKeyOf(k, repo) {
				issues = true
				zero = zero || isIssueZero(p.Owned[k])
			}
		}
		if issues && (held || zero) {
			out[RootsKey(repo)] = repo
		}
	}
	return out
}

func issueZero(owned map[string]json.RawMessage) (praxisstd.Issue, bool) {
	if len(owned["praxis"]) == 0 {
		return praxisstd.Issue{}, false
	}
	var px map[string]any
	if json.Unmarshal(owned["praxis"], &px) != nil {
		return praxisstd.Issue{}, false
	}
	is, err := praxisstd.FromForm(map[string]any{"praxis": px})
	return is, err == nil && is.K == 0
}

func isIssueZero(owned map[string]json.RawMessage) bool {
	_, ok := issueZero(owned)
	return ok
}

func rootRows(p Pass, repo string, leaving map[string]bool) ([]RootRow, bool) {
	rows := []RootRow{}
	for _, k := range slices.Sorted(maps.Keys(p.Children)) {
		if !isIssueKeyOf(k, repo) || leaving[k] {
			continue
		}
		owned, read := p.Owned[k]
		if !read {
			return nil, false
		}
		is, ok := issueZero(owned)
		if !ok {
			continue
		}
		var g struct {
			UpdatedAt string `json:"updated_at"`
		}
		_ = json.Unmarshal(owned["gh"], &g)
		rows = append(rows, RootRow{Form: p.Children[k], Topic: is.Topic, Status: string(is.Status), UpdatedAt: g.UpdatedAt})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].UpdatedAt > rows[j].UpdatedAt })
	return rows, true
}

func rootsWrites(p Pass, roots map[string]string, leaving map[string]bool) []plugin.FormWrite {
	if p.Owned == nil {
		return nil
	}
	var out []plugin.FormWrite
	for _, key := range slices.Sorted(maps.Keys(roots)) {
		rows, whole := rootRows(p, roots[key], leaving)
		if !whole {
			continue
		}
		raw := mustJSON(rows)
		if _, held := p.Children[key]; held && sameJSON(p.Owned[key][model.GHCacheRootsRowsKey], raw) {
			continue
		}
		out = append(out, plugin.FormWrite{Key: key, Set: map[string]json.RawMessage{model.GHCacheRootsRowsKey: raw}})
	}
	return out
}
