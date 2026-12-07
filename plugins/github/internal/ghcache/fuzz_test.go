package ghcache

// Fuzz: the PR title/body parsers and the config reader over any input a PR, a form or a seat
// could carry (scripts/fuzz.sh runs every target).

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzParseTitle: no panic; a stack position is non-negative; every topic is trimmed and non-empty.
func FuzzParseTitle(f *testing.F) {
	for _, s := range []string{
		"[Effort ledger][3-5] fix(cache): keep the key", "[effort 2.1/4] feat: x", "[ ] [a][b] chore!: y",
		"[99999999999999999999-1] fix: overflow", "no tags at all", "[[nested]] x",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, title string) {
		var p Parsed
		ParseTitle(&p, title)
		if s := p.Stack; s != nil && (s.K < 0 || s.Sub < 0 || s.N < 0) {
			t.Fatalf("ParseTitle(%q) stack %+v has a negative position", title, *s)
		}
		for _, tg := range p.Topics {
			if tg == "" || tg != strings.TrimSpace(tg) {
				t.Fatalf("ParseTitle(%q) topic %q is empty or untrimmed", title, tg)
			}
		}
	})
}

// FuzzParseBody: no panic; every linked issue number is a real one (> 0); evidence values are at
// most EvidenceLine bytes and stay valid UTF-8 when the body is.
func FuzzParseBody(f *testing.F) {
	for _, s := range []string{
		"Fixes #12\nPart of #3\nDesign #4\nTests: ran 9 rows\nCI: green\n",
		"closes #0", "fixes #99999999999999999999", "Agent: figaro/0.102.6 model=opus\n",
		"Written by [figaro](https://x) 0.102 (opus)\n*Created by Praxis*\n",
		"Peer: " + strings.Repeat("é", 400),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		var p Parsed
		ParseBody(&p, body)
		for name, ns := range map[string][]int{"fixes": p.Links.Fixes, "part_of": p.Links.PartOf, "design": p.Links.Design} {
			for _, n := range ns {
				if n <= 0 {
					t.Fatalf("ParseBody(%q) links %s #%d (not an issue number)", body, name, n)
				}
			}
		}
		if e := p.Evidence; e != nil {
			for _, v := range []string{e.Peer, e.Tests, e.CI, e.Premerge, e.Hold} {
				if len(v) > EvidenceLine {
					t.Fatalf("ParseBody(%q) evidence line %d bytes > %d", body, len(v), EvidenceLine)
				}
				if utf8.ValidString(body) && !utf8.ValidString(v) {
					t.Fatalf("ParseBody(%q) cut evidence into invalid UTF-8: %q", body, v)
				}
			}
		}
	})
}

// FuzzParseConfig: any config JSON is judged without a panic.
func FuzzParseConfig(f *testing.F) {
	f.Add([]byte(`{"max":160,"repos":["acme/widget"],"ttl":{"closed":"2h"},"rules":[{"prs":[1,2],"repo":"acme/widget","tier":"front"},{"label":["x"],"tier":"warm"}]}`))
	f.Add([]byte(`{"max":168}`))
	f.Add([]byte(`{"rules":[{"tier":"nope"}]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _, _ = ParseConfig(json.RawMessage(raw))
	})
}

// FuzzEitherKey: eitherKey and parseEitherKey round-trip for any repo without a NUL.
func FuzzEitherKey(f *testing.F) {
	f.Add("acme/widget", 41)
	f.Add("", -1)
	f.Fuzz(func(t *testing.T, repo string, n int) {
		if strings.Contains(repo, "\x00") {
			return
		}
		r, m, ok := parseEitherKey(eitherKey(repo, n))
		if !ok || r != repo || m != n {
			t.Fatalf("parseEitherKey(eitherKey(%q, %d)) = %q, %d, %v", repo, n, r, m, ok)
		}
	})
}
