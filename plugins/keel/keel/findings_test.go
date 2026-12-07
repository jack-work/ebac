//go:build findings

package keel

import (
	"testing"
	"unicode/utf8"
)

func TestFindingSeatNametagCutsARuneInHalf(t *testing.T) {
	for _, n := range seatNametags("000000\u292f", []string{"admin"}) {
		if !utf8.ValidString(n) {
			t.Errorf("seat nametag %q is not valid UTF-8", n)
		}
	}
}
