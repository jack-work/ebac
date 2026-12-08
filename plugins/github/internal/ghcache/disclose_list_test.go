package ghcache

import "github.com/jack-work/ebac/sdk/disclose"

// The tests read a stand-in deployment list of internal names (public ebac ships none).
func init() { disclose.SetTermsForTest(disclose.TestList) }
