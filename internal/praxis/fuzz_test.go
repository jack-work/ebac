package praxis

// Fuzz: the praxis validator never panics on any issue a form or a body could carry, and every
// refusal is a typed *Refusal (its alarm key is what sync.alarm writes).

import (
	"encoding/json"
	"errors"
	"testing"
)

func fuzzParent(has bool, num int, open bool, st string, n int) *ParentState {
	if !has {
		return nil
	}
	return &ParentState{Number: num, Open: open, Status: Status(st), N: n}
}

func checkRefusal(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("%s returned an untyped error %T: %v", what, err, err)
	}
	if r.Rule == "" {
		t.Fatalf("%s refused with an empty rule: %v", what, err)
	}
}

// FuzzValidate: Validate, ValidateNew and ValidateUpdate over any decoded issue and parent.
func FuzzValidate(f *testing.F) {
	f.Add([]byte(`{"topic":"cache","k":1,"n":2,"summary":"s","delivers":"d","status":"claimed"}`), true, 10, true, "split", 2)
	f.Add([]byte(`{"number":5,"topic":"t","k":3,"n":2,"status":"resolved","reason":"superseded:#4","prs":[1,2]}`), false, 0, false, "", 0)
	f.Add([]byte(`{"k":-1,"n":0,"status":"pr-open","children":[{}]}`), true, -1, false, "done", -5)
	f.Fuzz(func(t *testing.T, data []byte, has bool, pnum int, popen bool, pst string, pn int) {
		var i Issue
		if json.Unmarshal(data, &i) != nil {
			return
		}
		p := fuzzParent(has, pnum, popen, pst, pn)
		checkRefusal(t, "Validate", Validate(i, p))
		checkRefusal(t, "ValidateNew", ValidateNew(i, p))
		checkRefusal(t, "ValidateUpdate", ValidateUpdate(i, p))
	})
}

// FuzzFromForm: any form JSON is read without a panic; what it yields validates without a panic.
func FuzzFromForm(f *testing.F) {
	f.Add([]byte(`{"praxis":{"topic":"t","k":1,"n":1,"status":"claimed"}}`))
	f.Add([]byte(`{"praxis.topic":"t","praxis.k":"1","praxis.status":"done","praxis.prs":[3]}`))
	f.Add([]byte(`{"praxis":7}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var form map[string]any
		if json.Unmarshal(data, &form) != nil {
			return
		}
		i, err := FromForm(form)
		if err != nil {
			return
		}
		checkRefusal(t, "Validate(FromForm)", Validate(i, nil))
	})
}

// FuzzValidateEdge: any (from, to) pair is judged without a panic, typed when refused, and a refused
// edge is never one Next offers.
func FuzzValidateEdge(f *testing.F) {
	f.Add("claimed", "in-progress")
	f.Add("", "claimed")
	f.Add("done", "claimed")
	f.Fuzz(func(t *testing.T, from, to string) {
		err := ValidateEdge(Status(from), Status(to))
		checkRefusal(t, "ValidateEdge", err)
		if err != nil {
			for _, s := range Next(Status(from)) {
				if s == Status(to) {
					t.Fatalf("ValidateEdge(%q, %q) refuses an edge Next(%q) offers: %v", from, to, from, err)
				}
			}
		}
	})
}
