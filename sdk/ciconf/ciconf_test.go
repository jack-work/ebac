package ciconf

import (
	"fmt"
	"strings"
	"testing"
)

func files(m map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if s, ok := m[p]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("no such file %s", p)
	}
}

func env(v string) func(string) string { return func(string) string { return v } }

// Unset: no names (public ebac names none). Set: the file replaces them; set
// but unreadable, malformed or inconsistent refuses to start.
func TestLoad(t *testing.T) {
	good := `{"pipelines":[{"name":"Runtime Pipeline"},{"name":"Rust Pipeline","alt_proof":"rust_not_ours"}],
"queue_prefix":"work.","fast_jobs":["work.lint","work.unit"],"test_jobs":["work.unit"],"lint_job":"work.lint"}`
	fs := files(map[string]string{
		"/good":    good,
		"/unknown": `{"pipelines":[],"extra":1}`,
		"/noname":  `{"pipelines":[{"name":" "}]}`,
		"/badlint": `{"fast_jobs":["a"],"lint_job":"b"}`,
		"/badtest": `{"fast_jobs":["a"],"test_jobs":["b"]}`,
		"/junk":    `not json`,
		"/trail":   `{} {}`,
		"/trail2":  `{"fast_jobs":[]} junk`,
		"/trail3":  `{"fast_jobs":[]}}`,
	})
	if n, err := load(env(""), fs); err != nil || len(n.Pipelines) != 0 || n.QueuePrefix != "" || len(n.FastJobs) != 0 {
		t.Fatalf("unset: %+v %v", n, err)
	}
	n, err := load(env("/good"), fs)
	if err != nil || len(n.Pipelines) != 2 || n.Pipelines[1].AltProof != "rust_not_ours" || n.LintJob != "work.lint" {
		t.Fatalf("good: %+v %v", n, err)
	}
	if !n.HasPrefix("work.unit") || n.HasPrefix("other.unit") || n.Short("work.unit") != "unit" || !n.IsFast("work.lint") || n.IsTest("work.lint") {
		t.Fatalf("helpers: %+v", n)
	}
	for _, p := range []string{"/missing", "/unknown", "/noname", "/badlint", "/badtest", "/junk", "/trail", "/trail2", "/trail3"} {
		if _, err := load(env(p), fs); err == nil || !strings.Contains(err.Error(), EnvFile) {
			t.Errorf("%s: want a refusal naming %s, got %v", p, EnvFile, err)
		}
	}
	if (Names{}).HasPrefix("anything") || (Names{}).Short("x.y") != "x.y" {
		t.Fatal("no prefix: nothing belongs, nothing is dropped")
	}
}

func TestSetForTest(t *testing.T) {
	restore := SetForTest(Names{QueuePrefix: "t."})
	if Get().QueuePrefix != "t." {
		t.Fatal("set")
	}
	restore()
	if Get().QueuePrefix == "t." {
		t.Fatal("restore")
	}
}
