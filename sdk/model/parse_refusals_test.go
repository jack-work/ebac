package model

import "testing"

// Found by FuzzParsePRRef: ParsePRRef accepted references that name no PR.
func TestParsePRRefRefusesWhatNamesNoPR(t *testing.T) {
	for _, s := range []string{"a/b#0", "a/b#-3", "/#1", "a/#1", "/b#1", "a/b/c#1", "https://h//r/pull/1", "https://h/o//pull/1", "https://h/o/r/pull/0", "https://h/o/r/pull/-2",
		// names a forge cannot hold, so owner/repo#n does not round-trip
		":// /0/pull/1", "://0/#/pull/1", "a b/c#1", "a/b c#1", "a/b%2Ec#1"} {
		if r, err := ParsePRRef(s); err == nil {
			t.Errorf("ParsePRRef(%q) = %+v, want a refusal", s, r)
		}
	}
	for _, s := range []string{"acme/widget#41", "https://github.com/acme/widget/pull/41"} {
		if _, err := ParsePRRef(s); err != nil {
			t.Errorf("ParsePRRef(%q): %v (control must parse)", s, err)
		}
	}
}
