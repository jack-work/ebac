package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddKeelRefusesBareNamesAndBadGlobsBeforeItReachesFigaro(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--waiting-on", "admin"}, `--waiting-on "admin" is not a nametag`},
		{[]string{"--waiting-on", "admin ⟩ admin", "--self", "Reviewer"}, `--self "Reviewer" is not a nametag`},
		{[]string{"--waiting-on", "admin ⟩ admin", "--paths", "2026/**/design*.md"}, "** works only as a trailing /**"},
		{[]string{"--waiting-on", "admin ⟩ admin", "--paths", "2026/[/x.md"}, "syntax error in pattern"},
	} {
		args := append([]string{"--name", "whotest", "--repo", "jack/notes"}, c.args...)
		err := cmdAddKeel(context.Background(), globals{figaro: filepath.Join(t.TempDir(), "no-daemon.sock")}, args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
}
