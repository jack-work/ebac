package grants

import "testing"

// The approval page is the deployment's (PageEnv); public ebac names none.
// RED if a host is hard-coded again.
func TestPageComesFromTheDeployment(t *testing.T) {
	t.Setenv(PageEnv, "")
	if got := Page(); got != "the grants page" {
		t.Fatalf("unset: %q", got)
	}
	t.Setenv(PageEnv, "https://approve.example/grants/")
	if got := Page(); got != "https://approve.example/grants/" {
		t.Fatalf("set: %q", got)
	}
}
