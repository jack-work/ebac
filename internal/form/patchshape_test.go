package form

import (
	"errors"
	"fmt"
	"testing"
)

// RED before this change: figaro 0.103.2's patch-shape refusal ("... a dot in a
// member name under system or runtime ...; nest it instead") was not a
// refusal, so a critic whose state write was refused every round (a hub mirror
// critic since 12-09 02:11Z) stayed "ok" in ebac ls. GREEN: it is a refusal (the
// critic turns unhealthy, fail closed); an outage is not.
func TestPatchShapeIsRefused(t *testing.T) {
	shape := fmt.Errorf("write @0dda: %w", errors.New(`jsonrpc error -32000: figaro.set: patch names the member "system/ebac/runtime/band_hub/desc/a...b", and a dot in a member name under system or runtime reads as a path once the form is exported; nest it instead`))
	if !Refused(shape) {
		t.Fatalf("patch-shape refusal not Refused: %v", shape)
	}
	reworded := errors.New(`figaro.set: patch names the member "system/x/a.b", and a dot there reads as a path once the form is exported`)
	if !Refused(reworded) {
		t.Fatalf("a reworded patch-shape refusal (no 'nest it instead') not Refused: %v", reworded)
	}
	if Refused(errors.New("figaro.set: connection reset by peer")) || Refused(errors.New("jsonrpc error -32000: figaro.set: store busy")) || Refused(nil) {
		t.Fatal("an outage or nil read as a refusal")
	}
}
