package ghcache

import "github.com/gluck/ebac/sdk/plugin"

// restoreIdleIssues is the #71gg restore, not yet built (red: the rows
// compile and fail on behaviour).
func restoreIdleIssues(p Pass, st *State, forms []plugin.FormWrite) []plugin.FormWrite { return forms }
