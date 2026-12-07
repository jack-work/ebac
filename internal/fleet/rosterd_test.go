package fleet

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// shortDir is a temp dir short enough for a unix socket path (108 bytes).
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "rd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d); os.RemoveAll(d + "-endpoint") })
	return d
}

func endpoint(t *testing.T, uid int) (*RosterServer, string) {
	t.Helper()
	r := &RosterServer{UID: uid}
	root := shortDir(t)
	t.Cleanup(func() { os.RemoveAll(root + "-endpoint") })
	path := RosterSock(root)
	ln, err := r.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go r.Serve(ctx, ln)
	return r, path
}

// The endpoint's file is ebacd.sock in its own directory <state root>-endpoint
// (literal: the CLI, the unit and the sandbox grant agree on it), 0700, the
// socket 0600, and a stale file there is replaced.
func TestTheEndpointIsEbacdSockIn0600AndReplacesAStaleFile(t *testing.T) {
	root := shortDir(t)
	t.Cleanup(func() { os.RemoveAll(root + "-endpoint") })
	path := RosterSock(root)
	if path != root+"-endpoint/ebacd.sock" || RosterDir(root+"/") != root+"-endpoint" {
		t.Fatalf("endpoint path %s, dir %s; want %s", path, RosterDir(root+"/"), root+"-endpoint/ebacd.sock")
	}
	if err := os.MkdirAll(root+"-endpoint", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := (&RosterServer{UID: os.Getuid()}).Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("endpoint file mode %v; want a 0600 socket", fi.Mode())
	}
}

// The endpoint's directory is 0700, also when it was there, wider, before.
func TestTheEndpointDirectoryIs0700(t *testing.T) {
	root := shortDir(t)
	if err := os.MkdirAll(RosterDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := (&RosterServer{UID: os.Getuid()}).Listen(RosterSock(root))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Stat(RosterDir(root))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("endpoint dir %v %v; want 0700", fi, err)
	}
}

// A second ebacd never unlinks an endpoint another one still answers on (review
// N2: the first would keep listening on an unlinked inode, and ls would fail
// for everyone once the second died).
func TestASecondListenRefusesALiveEndpoint(t *testing.T) {
	_, path := endpoint(t, os.Getuid())
	_, err := (&RosterServer{UID: os.Getuid()}).Listen(path)
	if err == nil || err.Error() != path+": another ebacd answers on this endpoint" {
		t.Fatalf("second listen: %v", err)
	}
	if _, err := AskForm(context.Background(), path, "x"); err == nil || err.Error() != "ebacd has not built its roster yet (it does after its first listing)" {
		t.Fatalf("the first endpoint after a refused second listen: %v", err)
	}
}

// The endpoint answers the roster it was last given, with when it was built, and
// a critic's form id.
func TestTheEndpointAnswersTheLastRosterAndAFormID(t *testing.T) {
	r, path := endpoint(t, os.Getuid())
	at := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	r.Set([]RosterRow{{Critic: "c1", Form: "@f1"}}, RosterSummary{Critics: 1}, map[string]string{"c1": "@f1"}, at)
	rep, err := AskRoster(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.BuiltAt.Equal(at) || len(rep.Critics) != 1 || rep.Critics[0].Critic != "c1" || rep.Summary.Critics != 1 {
		t.Fatalf("roster %+v; want c1 built %s", rep, at)
	}
	id, err := AskForm(context.Background(), path, "c1")
	if err != nil || id != "@f1" {
		t.Fatalf("form of c1: %q %v; want @f1", id, err)
	}
	if _, err := AskForm(context.Background(), path, "nope"); err == nil || err.Error() != `ebacd's roster (built 2026-12-01T20:00:00Z) has no critic "nope"` {
		t.Fatalf("unknown critic: %v", err)
	}
}

// Before its first listing ebacd has no roster: the endpoint says so, never an
// empty fleet (zero critics would read as every critic gone).
func TestTheEndpointAnswersNoRosterBeforeItsFirstBuild(t *testing.T) {
	_, path := endpoint(t, os.Getuid())
	if _, err := AskRoster(context.Background(), path); err == nil || err.Error() != "ebacd has not built its roster yet (it does after its first listing)" {
		t.Fatalf("before the first build: %v", err)
	}
}

// The endpoint answers ebacd's own uid only (SO_PEERCRED). Here the test process
// stands for another uid: the server is told to answer uid+1.
func TestTheEndpointRefusesAnotherUID(t *testing.T) {
	r, path := endpoint(t, os.Getuid()+1)
	r.Set(nil, RosterSummary{}, nil, time.Now())
	_, err := AskRoster(context.Background(), path)
	want := fmt.Sprintf("uid %d refused: ebacd's roster answers uid %d only (run ebac through its wrapper)", os.Getuid(), os.Getuid()+1)
	if err == nil || err.Error() != want {
		t.Fatalf("another uid: %v; want %q", err, want)
	}
}

// No endpoint (ebacd down): ErrNoRosterEndpoint, which the CLI turns into an error
// naming --live.
func TestNoEndpointIsErrNoRosterEndpoint(t *testing.T) {
	_, err := AskRoster(context.Background(), RosterSock(shortDir(t)))
	if !errors.Is(err, ErrNoRosterEndpoint) {
		t.Fatalf("no endpoint: %v; want ErrNoRosterEndpoint", err)
	}
}
