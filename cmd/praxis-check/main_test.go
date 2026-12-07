package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/model"
)

const child = `{"form":{"praxis":{"topic":"T","k":1,"n":1,"parent":1000,"summary":"First piece","delivers":"one outcome","status":"in-progress"}},"parent":{"number":1000,"open":true,"status":"split"}}`

func call(t *testing.T, verb, in string) (int, map[string]string) {
	t.Helper()
	return callSigned(t, verb, in, "")
}

func callSigned(t *testing.T, verb, in, sig string) (int, map[string]string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run([]string{verb}, sig, strings.NewReader(in), &out, &errb)
	m := map[string]string{}
	_ = json.Unmarshal(out.Bytes(), &m)
	return code, m
}

func TestValidateCleanExitsZero(t *testing.T) {
	if code, m := call(t, "validate", child); code != 0 {
		t.Fatalf("clean form: exit %d %v", code, m)
	}
}

func TestValidateRefusalExitsThreeWithRuleAndAlarm(t *testing.T) {
	in := strings.Replace(child, `"parent":1000,`, ``, 1)
	code, m := call(t, "validate", in)
	if code != 3 || m["rule"] != "no_parent" || m["alarm"] != "sync.alarm.praxis.no_parent" {
		t.Fatalf("want exit 3 no_parent, got %d %v", code, m)
	}
}

func TestRenderPrintsTitleAndBody(t *testing.T) {
	code, m := call(t, "render", child)
	if code != 0 || m["title"] != "[T][1-1] First piece" || !strings.HasPrefix(m["body"], "Part of #1000\nStack: 1 of 1\n") {
		t.Fatalf("render: %d %v", code, m)
	}
}

func TestBadInputExitsTwo(t *testing.T) {
	if code, _ := call(t, "validate", "{not json"); code != 2 {
		t.Fatalf("bad input: exit %d", code)
	}
	if code, _ := call(t, "nope", child); code != 2 {
		t.Fatalf("bad verb: exit %d", code)
	}
}

// #71hh: the parent's n (when given) bounds a child's k.
func TestValidateChildKOverTheParentsNExitsThree(t *testing.T) {
	in := strings.Replace(strings.Replace(child, `"k":1,"n":1,`, `"k":4,"n":4,`, 1), `"status":"split"}`, `"status":"split","n":3}`, 1)
	code, m := call(t, "validate", in)
	if code != 3 || m["rule"] != "k_over_parent_n" || m["detail"] != "child #0 has k = 4, but its parent #1000 has n = 3" {
		t.Fatalf("exit %d %v", code, m)
	}
}

// The claim is signed with the trusted praxis_signature, read from ebac's trusted config; with none it is signed
// "figaro builder", naming no one. RED if the claim ignores the trusted value or the unset one names someone.
func TestRenderSignsTheClaimWithTheTrustedSignature(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"trusted":{"praxis_signature":"Ada Example's agents (figaro builder)"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	form.ResetTrusted(p)
	t.Cleanup(func() { form.ResetTrusted(model.TrustedConfigPath) })
	code, m := callSigned(t, "render", child, form.TrustedConfig().PraxisSignature)
	if code != 0 || m["claim"] != "Claimed by Ada Example's agents (figaro builder)." {
		t.Fatalf("trusted signature: %d %q", code, m["claim"])
	}
	code, m = call(t, "render", child)
	if code != 0 || m["claim"] != "Claimed by figaro builder." {
		t.Fatalf("unset signature: %d %q", code, m["claim"])
	}
}
