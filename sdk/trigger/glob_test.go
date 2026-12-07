package trigger

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestGlobManyDoubleStarsIsNotExponential(t *testing.T) {
	g := strings.Repeat("**/a/", 64) + "z"
	p := strings.TrimSuffix(strings.Repeat("a/", 256), "/")
	done := make(chan bool, 1)
	go func() { done <- Glob(g, p) }()
	select {
	case got := <-done:
		if got {
			t.Fatalf("Glob matched a path without the final z")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Glob with 64 '**' segments over a 256 segment path did not finish in 2s")
	}
}

func FuzzGlobCost(f *testing.F) {
	f.Add(6, 30, "a", "z")
	f.Add(12, 40, "a", "z")
	f.Add(40, 200, "b", "c")
	f.Fuzz(func(t *testing.T, stars, depth int, lit, tail string) {
		if stars < 0 || stars > 64 || depth < 0 || depth > 256 || strings.ContainsAny(lit+tail, "/*?[\\") {
			t.Skip()
		}
		g := strings.Repeat("**/"+lit+"/", stars) + tail
		p := strings.Repeat(lit+"/", depth) + "end"
		start := time.Now()
		Glob(g, p)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("Glob(%d stars, depth %d) took %s", stars, depth, d)
		}
	})
}

func BenchmarkGlobDoubleStars(b *testing.B) {
	for _, c := range []struct{ stars, depth int }{{4, 30}, {6, 30}, {12, 40}, {64, 256}} {
		g := strings.Repeat("**/a/", c.stars) + "z"
		p := strings.TrimSuffix(strings.Repeat("a/", c.depth), "/")
		b.Run(fmt.Sprintf("%dx%d", c.stars, c.depth), func(b *testing.B) {
			for b.Loop() {
				Glob(g, p)
			}
		})
	}
}
