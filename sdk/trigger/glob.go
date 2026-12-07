package trigger

import (
	"fmt"
	"path"
	"strings"
)

// Glob reports whether p matches g. Segments are separated by '/'; a segment
// "**" matches any number of whole segments (zero included); any other
// segment is a path.Match pattern for exactly one segment. An empty p never
// matches: an event with no path is not on any file.
func Glob(g, p string) bool {
	if p == "" {
		return false
	}
	return globSegs(strings.Split(g, "/"), strings.Split(p, "/"))
}

func globSegs(gs, ps []string) bool {
	at := make([]bool, len(ps)+1)
	at[0] = true
	for _, g := range gs {
		if g == "**" {
			for j := 1; j <= len(ps); j++ {
				at[j] = at[j] || at[j-1]
			}
			continue
		}
		live := false
		for j := len(ps); j > 0; j-- {
			at[j] = false
			if at[j-1] {
				at[j], _ = path.Match(g, ps[j-1])
				live = live || at[j]
			}
		}
		at[0] = false
		if !live {
			return false
		}
	}
	return at[len(ps)]
}

// CheckGlob refuses a pattern Glob could not apply: empty, a bad
// path.Match segment, or "**" glued to other text in one segment.
func CheckGlob(g string) error {
	if strings.TrimSpace(g) == "" {
		return fmt.Errorf("empty glob")
	}
	for _, seg := range strings.Split(g, "/") {
		if seg == "**" {
			continue
		}
		if strings.Contains(seg, "**") {
			return fmt.Errorf("segment %q: '**' must be a whole segment", seg)
		}
		if _, err := path.Match(seg, ""); err != nil {
			return fmt.Errorf("segment %q: %w", seg, err)
		}
	}
	return nil
}
