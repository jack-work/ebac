package scout

// Fuzz: the GraphQL reply decoders never panic on any reply GitHub (or a proxy cutting it) could
// send (scripts/fuzz.sh runs every target).

import (
	"encoding/json"
	"testing"
)

func FuzzScoutDecoders(f *testing.F) {
	for _, s := range []string{
		`{"search":{"nodes":[{"number":1,"title":"t"}],"pageInfo":{"hasNextPage":false}}}`,
		`{"r0":{"pullRequest":{"number":2,"mergeable":"MERGEABLE"}},"r1":null}`,
		`{"repository":{"pullRequest":{"files":{"nodes":[{"path":"a.go"}],"pageInfo":{"endCursor":"x"}}}}}`,
		`{"t0":{"object":{"oid":"abc"}}}`, `null`, `[]`, `{"r0":7}`,
	} {
		f.Add([]byte(s), "abc", "refs/heads/main")
	}
	f.Fuzz(func(t *testing.T, data []byte, sha, ref string) {
		raw := json.RawMessage(data)
		_, _ = decodeSearch(raw)
		_, _, _ = decodeBatch(raw)
		_, _, _ = decodeFiles(raw)
		_, _ = decodeMerge(raw)
		_, _ = decodeRefs(raw, []string{ref})
		_, _ = decodeTrees(raw, []string{sha})
	})
}
