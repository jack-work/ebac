package ghcache

import (
	"fmt"
	"testing"
)

// #174 unit row on marksBatches (a new function: its red is mutants M2 and M5).

// Row "bytes": with searches that fill the first call, the byte cap cuts before the ref cap (every call <= 12000
// bytes unless it holds a single ref), and no ref is lost or doubled.
func TestMarksBatchesBoundBytesWithTheSearches(t *testing.T) {
	var ss []Search
	for i := 0; i < 20; i++ {
		ss = append(ss, Search{Alias: fmt.Sprintf("s%d", i), Query: fmt.Sprintf("repo:o/r is:pr is:open author:someone-with-a-long-login-%d", i)})
	}
	var due []Ref
	for i := 0; i < 40; i++ {
		due = append(due, Ref{Repo: "o/r", N: 1000 + i})
	}
	bs := marksBatches(ss, due)
	if len(bs) < 2 || len(bs[0]) >= 40 {
		t.Fatalf("%d batches, first of %d refs; want the byte cap to cut the first call below 40 refs", len(bs), len(bs[0]))
	}
	n := 0
	for i, b := range bs {
		var bss []Search
		if i == 0 {
			bss = ss
		}
		if q := MarksQuery(bss, b); len(q) > 12000 && len(b) > 1 {
			t.Fatalf("batch %d: %d bytes over %d refs; want <= 12000", i, len(q), len(b))
		}
		n += len(b)
	}
	if n != 40 {
		t.Fatalf("%d refs across the batches; want 40", n)
	}
}
