package keel

import (
	"fmt"
	"path"
	"strings"

	"github.com/jack-work/ebac/sdk/model"
)

const NametagSep = " ⟩ "

func IsNametag(n string) bool {
	alias, account, ok := strings.Cut(strings.TrimSpace(n), NametagSep)
	return ok && strings.TrimSpace(alias) != "" && strings.TrimSpace(account) != "" && !strings.Contains(account, NametagSep)
}

func CheckNames(ref *model.KeelRef) error {
	var bad []string
	for _, l := range []struct {
		flag  string
		names []string
	}{{"--waiting-on", ref.WaitingOn}, {"--self", ref.Self}} {
		for _, n := range l.names {
			if n = strings.TrimSpace(n); n != "" && !IsNametag(n) {
				bad = append(bad, fmt.Sprintf("%s %q is not a nametag (want \"alias%saccount\" exactly as keel's threads show it, e.g. %q)",
					l.flag, n, NametagSep, n+NametagSep+"<account>"))
			}
		}
	}
	if len(bad) == 0 {
		return nil
	}
	return fmt.Errorf("%s: a bare name matches no comment, so it never wakes the seat and never silences its own", strings.Join(bad, "; "))
}

func CheckPaths(globs []string) error {
	for _, g := range globs {
		if _, err := path.Match(g, ""); err != nil {
			return fmt.Errorf("--paths %q: %w", g, err)
		}
		dir, subtree := strings.CutSuffix(g, "/**")
		if subtree && !strings.ContainsAny(dir, "*?[\\") {
			continue
		}
		if strings.Contains(g, "**") {
			return fmt.Errorf("--paths %q: ** works only as a trailing /** after a literal directory; * stands for one path segment (2026/*/*/name*.md)", g)
		}
	}
	return nil
}

func CheckRef(ref *model.KeelRef) error {
	if err := CheckPaths(ref.Paths); err != nil {
		return err
	}
	return CheckNames(ref)
}
