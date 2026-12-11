package model

import (
	"reflect"
	"testing"
)

// A review key's stamp covers its ref and head, a verdict's its ref and
// head: editing any of them after stamping changes what is signed.
func TestKeelStampFieldsBindRefAndHead(t *testing.T) {
	cfg := KeelReviewConfig{Doc: "notes/a.md", Ref: "refs/scratch/lane/draft", Head: "5e7a9c1b3d5f7a9c0e2b4d6f8a1c3e5b7d9f0a24",
		Reviewers: []string{"rv-0001-1"}, AuthorRole: "Lane Quill", ByAria: "0000000000000000000000000000c0de", At: "2031-04-02T10:00:00Z"}
	v := KeelVerdict{Verdict: "pass", Ref: cfg.Ref, Rev: cfg.Head, Repo: "example-org/ledger", Doc: cfg.Doc}
	base := KeelConfigStampFields("@00000000000000000000000000003f11", "rv-0001", "example-org/ledger", cfg)
	vbase := KeelVerdictStampFields("@00000000000000000000000000003f11", "rv-0001", "rv-0001-1", v)
	for name, mut := range map[string]func(*KeelReviewConfig){
		"ref":  func(c *KeelReviewConfig) { c.Ref = "refs/scratch/lane/other" },
		"head": func(c *KeelReviewConfig) { c.Head = "c4e6a8b0d2f4a6c8e0b2d4f6a8c0e2b4d6f8a1c9" },
	} {
		c := cfg
		mut(&c)
		if reflect.DeepEqual(base, KeelConfigStampFields("@00000000000000000000000000003f11", "rv-0001", "example-org/ledger", c)) {
			t.Errorf("review stamp does not cover %s", name)
		}
	}
	for name, mut := range map[string]func(*KeelVerdict){
		"ref":  func(x *KeelVerdict) { x.Ref = "refs/scratch/lane/other" },
		"head": func(x *KeelVerdict) { x.Rev = "c4e6a8b0d2f4a6c8e0b2d4f6a8c0e2b4d6f8a1c9" },
	} {
		x := v
		mut(&x)
		if reflect.DeepEqual(vbase, KeelVerdictStampFields("@00000000000000000000000000003f11", "rv-0001", "rv-0001-1", x)) {
			t.Errorf("verdict stamp does not cover %s", name)
		}
	}
}
