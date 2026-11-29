package forge

import (
	"encoding/json"
	"strings"
	"testing"
)

// probeDoc is one probe answer: two threads in the given order, one PR comment stamped commentAt, one review edited
// at reviewEditedAt, a thread comment saying body (a field no probe asks: it rides along in a deep-read answer).
func probeDoc(threadOrder [2]string, commentAt, reviewEditedAt, body string) json.RawMessage {
	thread := func(id string) string {
		return `{"id":"` + id + `","isResolved":false,"isOutdated":false,"comments":{"totalCount":1,"nodes":[{"body":"` + body + `"}]}}`
	}
	return json.RawMessage(`{"updatedAt":"2026-11-29T10:00:00Z","headRefOid":"abc","state":"OPEN","merged":false,"isDraft":false,
  "reviewDecision":"","baseRefName":"main","title":"t","pending":{"nodes":[]},
  "reviews":{"totalCount":1,"nodes":[{"id":"R1","lastEditedAt":"` + reviewEditedAt + `"}]},
  "comments":{"totalCount":1,"nodes":[{"id":"IC1","updatedAt":"` + commentAt + `"}]},
  "reviewThreads":{"totalCount":2,"nodes":[` + thread(threadOrder[0]) + `,` + thread(threadOrder[1]) + `]}}`)
}

// The same threads in another order are the same fingerprint (GitHub's order is stable, a digest must not depend on
// it).
func TestFingerprintIgnoresThreadOrder(t *testing.T) {
	a := fingerprint(probeDoc([2]string{"T1", "T2"}, "c1", "e1", "x"))
	b := fingerprint(probeDoc([2]string{"T2", "T1"}, "c1", "e1", "x"))
	if a != b || len(a) != 16 {
		t.Fatalf("fingerprints %q and %q; want one 16-hex digest", a, b)
	}
}

// #84: a fingerprint digests exactly probeSel's fields: a field no probe asks (a thread comment's body, carried by a
// deep-read answer) does not move it; an edited PR comment (updatedAt) and a review edited in place (lastEditedAt)
// do.
func TestFingerprintDigestsOnlyTheProbesFields(t *testing.T) {
	base := fingerprint(probeDoc([2]string{"T1", "T2"}, "c1", "e1", "x"))
	if got := fingerprint(probeDoc([2]string{"T1", "T2"}, "c1", "e1", "y")); got != base {
		t.Fatalf("a thread comment body moved the fingerprint: %q != %q", got, base)
	}
	if got := fingerprint(probeDoc([2]string{"T1", "T2"}, "c2", "e1", "x")); got == base {
		t.Fatal("an edited PR comment (updatedAt) did not move the fingerprint")
	}
	if got := fingerprint(probeDoc([2]string{"T1", "T2"}, "c1", "e2", "x")); got == base {
		t.Fatal("a review edited in place (lastEditedAt) did not move the fingerprint")
	}
	if got := fingerprint(json.RawMessage(`not json`)); !strings.HasPrefix(got, "undecodable:") {
		t.Fatalf("an undecodable answer: %q", got)
	}
}
