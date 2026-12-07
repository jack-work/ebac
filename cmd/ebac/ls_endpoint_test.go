package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro/figarotest"
)

// fakeEbacd answers ebacd's roster endpoint protocol (one JSON request line, one
// JSON reply line) at <state>-endpoint/ebacd.sock, as ebacd does (#102): the
// roster built 42 s ago, and form for any critic.
func fakeEbacd(t *testing.T, state, form string) {
	t.Helper()
	if err := os.MkdirAll(state+"-endpoint", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state + "-endpoint") })
	ln, err := net.Listen("unix", filepath.Join(state+"-endpoint", "ebacd.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	built := time.Now().Add(-42 * time.Second).UTC()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var q struct{ Op string }
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				_ = json.Unmarshal(line, &q)
				rep := map[string]any{"built_at": built}
				switch q.Op {
				case "roster":
					rep["summary"] = map[string]any{"critics": 1}
					rep["critics"] = []map[string]any{{"critic": "c1", "form": form}}
				case "form":
					rep["form"] = form
				}
				_ = json.NewEncoder(c).Encode(rep)
			}()
		}
	}()
}

// stateDir is a temp EBAC_STATE short enough for a unix socket path.
func stateDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "es")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d); os.RemoveAll(d + "-endpoint") })
	t.Setenv("EBAC_STATE", d)
	return d
}

func critics30(t *testing.T) (*figarotest.Angelus, []string) {
	ids := figarotest.FormIDs(30)
	fa := figarotest.New(t)
	for _, id := range ids {
		fa.Rows = append(fa.Rows, rpc.FigaroInfoResponse{ID: id, Kind: "form", Name: "ebac-" + id[28:]})
	}
	return fa, ids
}

func stdoutOf(t *testing.T, run func() error) ([]byte, error) {
	t.Helper()
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	err := run()
	w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	return b, err
}

// #102: `ebac ls -j` answers from ebacd's roster over its endpoint, with the
// roster's age, and calls figaro not once. RED at 0ed1b7f: ls listed figaro
// and read every critic form twice (source "live").
func TestLsAnswersFromEbacdsEndpointWithoutCallingFigaro(t *testing.T) {
	state := stateDir(t)
	fa, ids := critics30(t)
	fakeEbacd(t, state, ids[0])
	out, err := stdoutOf(t, func() error { return cmdLs(context.Background(), globals{figaro: fa.Sock}, []string{"-j"}) })
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Source  string `json:"source"`
		Age     int    `json:"age_seconds"`
		Critics []struct{ Critic, Form string }
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// 42 s old when built; 43 only if this run stalled a whole second.
	if got.Source != "ebacd" || (got.Age != 42 && got.Age != 43) || len(got.Critics) != 1 || got.Critics[0].Critic != "c1" || got.Critics[0].Form != ids[0] {
		t.Fatalf("ls -j %s; want source ebacd, age 42, critic c1 on %s", out, ids[0])
	}
	if n := fa.Dialled(); n != 0 {
		t.Fatalf("ls dialled figaro %d times; want 0", n)
	}
}

// ebacd down: ls is an error naming --live, never a silent listing of figaro.
// RED at 0ed1b7f: ls listed figaro and succeeded.
func TestLsWithEbacdDownIsAnErrorNamingLive(t *testing.T) {
	state := stateDir(t)
	fa, _ := critics30(t)
	_, err := stdoutOf(t, func() error { return cmdLs(context.Background(), globals{figaro: fa.Sock}, []string{"-j"}) })
	want := fmt.Sprintf("ebac ls: ebacd's roster endpoint is not answering (is ebacd running? --live reads the forms instead): dial unix %s: connect: no such file or directory", filepath.Join(state+"-endpoint", "ebacd.sock"))
	if err == nil || err.Error() != want {
		t.Fatalf("ls with ebacd down: %v; want %q", err, want)
	}
	if n := fa.Dialled(); n != 0 {
		t.Fatalf("ls dialled figaro %d times; want 0", n)
	}
}

// #102: `ebac show --critic N` asks ebacd for N's form, then reads that ONE
// form (critic, snapshot and seat from the one read). RED at 0ed1b7f: show
// listed figaro and read every critic form to find N, then read it twice more.
func TestShowReadsOnlyTheFormEbacdNames(t *testing.T) {
	state := stateDir(t)
	fa, ids := critics30(t)
	fakeEbacd(t, state, ids[17])
	if _, err := stdoutOf(t, func() error {
		return cmdShow(context.Background(), globals{figaro: fa.Sock}, []string{"--critic", ids[17]})
	}); err != nil {
		t.Fatal(err)
	}
	if n := fa.Calls(rpc.MethodList); n != 0 {
		t.Errorf("show listed figaro %d times; want 0", n)
	}
	if n, m := fa.Reads(ids[17]), fa.Calls(rpc.MethodForm); n != 1 || m != 1 {
		t.Fatalf("show read %s %d times, %d form reads in all; want 1 and 1", ids[17], n, m)
	}
}
