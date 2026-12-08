package ghcache

import "github.com/gluck/ebac/sdk/disclose"

// The tests read a stand-in deployment list of internal names (public ebac ships none).
func init() { disclose.SetTermsForTest(disclose.TestList) }
