package main

import (
	"bytes"
	"errors"
	"testing"
)

// #156: every promote run ends with its figaro bill, methods sorted; a run
// over the cap fails (the unit's alarm); a run's own error wins over the cap.
func TestBillRPCs(t *testing.T) {
	counts := map[string]int{"figaro.list": 2, "figaro.form": 3, "figaro.attach": 1}
	const line = "queue promote: 6 figaro rpc(s): figaro.attach 1, figaro.form 3, figaro.list 2\n"
	for _, tc := range []struct {
		name   string
		cap    int
		runErr error
		want   string
	}{
		{"under the cap", 6, nil, ""},
		{"no cap", 0, nil, ""},
		{"over the cap", 5, nil, "queue promote: 6 figaro rpcs, over the cap of 5"},
		{"the run's error wins", 5, errors.New("boom"), "boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := billRPCs(&out, counts, tc.cap, tc.runErr)
			if out.String() != line {
				t.Fatalf("bill %q; want %q", out.String(), line)
			}
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("err %q; want %q", got, tc.want)
			}
		})
	}
}
