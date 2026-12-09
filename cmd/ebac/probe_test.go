package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The probe dials one socket, derived from the live one: a sibling runtime dir, never the live socket.
func TestProbeSocketIsASiblingOfTheLiveRuntimeDir(t *testing.T) {
	t.Setenv("FIGARO_SOCKET", "/run/user/1000/figaro/angelus.sock")
	s, err := probeSocket()
	if err != nil {
		t.Fatal(err)
	}
	if s != "/run/user/1000/figaro-probe/angelus.sock" {
		t.Fatalf("probe socket %q", s)
	}
}

// A live socket already inside the probe dir would make the probe dial the live daemon: refused.
func TestProbeRefusesWhenItsSocketIsTheLiveOne(t *testing.T) {
	t.Setenv("FIGARO_SOCKET", "/run/user/1000/figaro-probe/angelus.sock")
	if _, err := probeSocket(); err == nil || !strings.Contains(err.Error(), "is the live socket") {
		t.Fatalf("err %v; want the live-socket refusal", err)
	}
}

// The socket is never a caller's choice: --socket elsewhere is refused before anything is dialled.
func TestProbeRefusesACallerChosenSocket(t *testing.T) {
	t.Setenv("FIGARO_SOCKET", "/run/user/1000/figaro/angelus.sock")
	err := cmdProbe(context.Background(), globals{figaro: "/tmp/other.sock"}, []string{"--write"})
	if err == nil || !strings.Contains(err.Error(), "dials only /run/user/1000/figaro-probe/angelus.sock") {
		t.Fatalf("err %v; want the dials-only refusal", err)
	}
}

func TestProbeWithoutAStepIsAUsageError(t *testing.T) {
	if err := cmdProbe(context.Background(), globals{}, nil); err == nil || !strings.Contains(err.Error(), "usage: ebac probe") {
		t.Fatalf("err %v", err)
	}
}

// --live is follow-only: a write on the live daemon is refused before anything is dialled.
func TestProbeLiveRefusesAWrite(t *testing.T) {
	err := cmdProbe(context.Background(), globals{}, []string{"--live", "--write"})
	if err == nil || !strings.Contains(err.Error(), "--live only follows") {
		t.Fatalf("err %v; want the live-write refusal", err)
	}
}

// A figaro-probe dir that is a symlink to the live runtime dir resolves to the live socket: refused before a dial.
// Control: a real figaro-probe dir is not refused by this guard.
func TestProbeRefusesASymlinkToTheLiveSocket(t *testing.T) {
	rt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rt, "figaro"), 0o700); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(rt, "figaro", "angelus.sock")
	if err := os.WriteFile(live, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIGARO_SOCKET", live)
	if err := os.Symlink(filepath.Join(rt, "figaro"), filepath.Join(rt, "figaro-probe")); err != nil {
		t.Fatal(err)
	}
	err := cmdProbe(context.Background(), globals{}, []string{"--write"})
	if err == nil || !strings.Contains(err.Error(), "resolves to the live socket") {
		t.Fatalf("err %v; want the symlink refusal", err)
	}
	if err := os.Remove(filepath.Join(rt, "figaro-probe")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rt, "figaro-probe"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rt, "figaro-probe", "angelus.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdProbe(context.Background(), globals{}, []string{"--write"}); err != nil && strings.Contains(err.Error(), "resolves to the live socket") {
		t.Fatalf("a real probe dir was refused as the live socket: %v", err)
	}
}
