package scout

import "github.com/jack-work/ebac/sdk/ciconf"

// The tests' CI names (the deployment supplies the real ones: sdk/ciconf).
func init() {
	ciconf.SetForTest(ciconf.Names{
		Pipelines:   []ciconf.Pipeline{{Name: "Runtime PR Pipeline"}, {Name: "Rust PR Pipeline", AltProof: "rust_not_ours"}},
		QueuePrefix: "work.",
		FastJobs:    []string{"work.check-ni", "work.gate-kit", "work.gate-ext", "work.gate-services", "work.clippy-pr"},
		TestJobs:    []string{"work.gate-kit", "work.gate-ext", "work.gate-services"},
		LintJob:     "work.check-ni",
	})
}
