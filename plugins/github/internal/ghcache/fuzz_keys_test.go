package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	praxisstd "github.com/jack-work/ebac/internal/praxis"
	"github.com/jack-work/ebac/sdk/model"
)

func FuzzParseConfigBounds(f *testing.F) {
	f.Add([]byte(`{"repos":["acme/widget"],"rules":[{"author":["alice"],"tier":"hot"}],"max":10}`))
	f.Add([]byte(`{"repos":["acme/widget","acme/Widget"],"rules":[{"issues":[1,2],"repo":"acme/widget","tier":"cold"}]}`))
	f.Add([]byte(`{"repos":["a/b"],"rules":[{"label":["x\"y"],"tier":"warm"}],"ttl":{"closed":"-1h"}}`))
	f.Add([]byte(`{"repos":["a/b"],"rules":[{"prs":[3],"issues":[3],"repo":"a/b","tier":"front"}]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		c, ttl, err := ParseConfig(raw)
		if err != nil {
			return
		}
		if ttl <= 0 || c.Max < 1 || c.Max > MaxMax || len(c.Repos) == 0 || len(c.Rules) == 0 || len(c.Rules) > MaxRules {
			t.Fatalf("accepted config out of bounds: ttl %s max %d rules %d", ttl, c.Max, len(c.Rules))
		}
		seen := map[string]bool{}
		for _, r := range c.Repos {
			if seen[repoKey(r)] {
				t.Fatalf("two repos share slug %q", repoKey(r))
			}
			seen[repoKey(r)] = true
			for _, k := range []string{ChildKey(r, 1), IssueKey(r, 1), RootsKey(r)} {
				if !childKeyRe.MatchString(k) {
					t.Fatalf("repo %q gives key %q outside the child key rule", r, k)
				}
			}
		}
		for _, r := range c.Rules {
			for _, term := range append(append([]string{}, r.Label...), r.TitleTag...) {
				if strings.ContainsAny(term, "\"\\\n\r") {
					t.Fatalf("term %q would break a search query", term)
				}
			}
		}
	})
}

func FuzzEntityKeysDoNotCollide(f *testing.F) {
	f.Add("acme/widget", "acme/widget-issue", 5, 5)
	f.Add("a/x", "b/x-pr", 1, 2)
	f.Add("a/x-issue-1", "a/x", 3, 3)
	f.Fuzz(func(t *testing.T, r1, r2 string, n1, n2 int) {
		if !repoRe.MatchString(r1) || !repoRe.MatchString(r2) || n1 <= 0 || n2 <= 0 || repoKey(r1) == repoKey(r2) {
			t.Skip()
		}
		k1 := IssueKey(r1, n1)
		if !isIssueKeyOf(k1, r1) {
			t.Fatalf("%q is not an issue key of its own repo %q", k1, r1)
		}
		if isIssueKeyOf(k1, r2) {
			t.Fatalf("issue key %q of %q is read as an issue key of %q", k1, r1, r2)
		}
		k2 := ChildKey(r2, n2)
		for _, a := range []string{k1, RootsKey(r1)} {
			if a == k2 || a == RootsKey(r2) || a == IssueKey(r2, n2) {
				t.Fatalf("keys of %q and %q collide on %q", r1, r2, a)
			}
		}
		if isIssueKeyOf(ChildKey(r1, n1), r1) || isIssueKeyOf(RootsKey(r1), r1) {
			t.Fatalf("a PR or roots key reads as an issue key")
		}
	})
}

func FuzzParseTitleBody(f *testing.F) {
	f.Add("[topic][2-5][1-3] fix(scope): thing", "Fixes #12\nPart of #3\nPeer: ok\nAgent: figaro/1.0 model=x\n")
	f.Add("[a] [b] [series 3/9] x", "closes #99999999999999999999")
	f.Add("[] [[x]] ]", "Written by [figaro](u) v (m)\n*Created by Praxis*\n")
	f.Fuzz(func(t *testing.T, title, body string) {
		var p Parsed
		ParseTitle(&p, title)
		ParseBody(&p, body)
		if p.Stack != nil && (p.Stack.K < 0 || p.Stack.N < 0 || p.Stack.Sub < 0) {
			t.Fatalf("negative stack %+v from %q", p.Stack, title)
		}
		for _, l := range [][]int{p.Links.Fixes, p.Links.PartOf, p.Links.Design} {
			for i := 1; i < len(l); i++ {
				if l[i-1] >= l[i] {
					t.Fatalf("links not sorted and unique: %v", l)
				}
			}
		}
	})
}

func FuzzRenderedTitleParsesBack(f *testing.F) {
	f.Add("topic", "summary", uint8(2), uint8(5), uint8(1), uint8(3))
	f.Add("a b", "fix: x", uint8(0), uint8(1), uint8(0), uint8(0))
	f.Fuzz(func(t *testing.T, topic, summary string, k, n, pk, pn uint8) {
		if strings.ContainsAny(summary+topic, "\n\r") || stackTag.MatchString(strings.TrimSpace(topic)) {
			t.Skip()
		}
		is := praxisstd.Issue{Topic: topic, Summary: summary, Delivers: "d", Status: praxisstd.Claimed, K: int(k % 9), N: int(n%9) + 1}
		if is.K > 0 {
			is.Parent = 7
		}
		if pn%3 != 0 {
			is.Path = []praxisstd.Step{{K: int(pk%9) + 1, N: int(pn%9) + 1}}
		}
		r, err := praxisstd.Render(is, nil)
		if err != nil {
			return
		}
		var p Parsed
		ParseTitle(&p, r.Title)
		if p.Stack == nil {
			t.Fatalf("rendered title %q has no stack tag", r.Title)
		}
		if len(p.Topics) == 0 || p.Topics[0] != strings.TrimSpace(topic) {
			t.Fatalf("rendered title %q parses topics %q, want %q first", r.Title, p.Topics, strings.TrimSpace(topic))
		}
		last := is.N
		if p.Stack.K != is.K && len(is.Path) == 0 {
			t.Fatalf("title %q parsed k %d, want %d", r.Title, p.Stack.K, is.K)
		}
		_ = last
	})
}

func FuzzRootRowsAndKeys(f *testing.F) {
	f.Add([]byte{3, 1, 0, 1, 2, 0, 0, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 4 {
			t.Skip()
		}
		repo := "acme/widget"
		p := Pass{Config: &Config{Repos: []string{repo}}, Children: map[string]string{}, Owned: map[string]map[string]json.RawMessage{}}
		for i, c := range b {
			n := int(c%6) + 1
			key := IssueKey(repo, n)
			if c%7 == 6 {
				key = ChildKey(repo, n)
			}
			form := fmt.Sprintf("@%032x", i+1)
			p.Children[key] = form
			kk := int(c>>3) % 3
			px := map[string]any{"topic": fmt.Sprintf("t%d", n), "k": kk, "n": 3, "summary": "s", "delivers": "d", "status": "claimed"}
			p.Owned[key] = map[string]json.RawMessage{"praxis": model.MustJSON(px), "gh": model.MustJSON(map[string]string{"updated_at": fmt.Sprintf("2026-12-%02dT00:00:00Z", 1+int(c)%28)})}
		}
		rows, whole := rootRows(p, repo, nil)
		if !whole {
			t.Fatalf("every child read but rows incomplete")
		}
		prev := ""
		for i, r := range rows {
			if i > 0 && r.UpdatedAt > prev {
				t.Fatalf("rows not newest first: %v", rows)
			}
			prev = r.UpdatedAt
			var key string
			for k, f := range p.Children {
				if f == r.Form {
					key = k
				}
			}
			if !isIssueKeyOf(key, repo) {
				t.Fatalf("row %s for key %q which is not an issue key", r.Form, key)
			}
		}
		_ = entityMax(p)
		_ = heldEntities(p)
		for _, w := range rootsWrites(p, rootsKeys(p), nil) {
			if w.Key != RootsKey(repo) {
				t.Fatalf("roots write to %q", w.Key)
			}
		}
	})
}
