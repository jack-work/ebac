package disclose

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

type discloseTerm struct {
	src string
	re  *regexp.Regexp
}

// EnvList names the deployment's list file, which the daemon, the CLI and
// every plugin read. Set but unreadable, empty or invalid: the process does
// not start. Unset or empty: no list, and every forge text is refused.
const EnvList = "EBAC_DISCLOSE_NAMES"

type terms struct {
	list     []discloseTerm
	deployed bool
}

var discloseTerms = mustTerms(loadTerms(os.Getenv, os.ReadFile))

func loadTerms(getenv func(string) string, read func(string) ([]byte, error)) (terms, error) {
	p := getenv(EnvList)
	if p == "" {
		return terms{}, nil
	}
	b, err := read(p)
	if err != nil {
		return terms{}, fmt.Errorf("%s=%s: %v", EnvList, p, err)
	}
	ts := parseDisclose(string(b))
	if len(ts) == 0 {
		return terms{}, fmt.Errorf("%s=%s: no terms", EnvList, p)
	}
	return terms{list: ts, deployed: true}, nil
}

func mustTerms(ts terms, err error) terms {
	if err != nil {
		panic("disclose: " + err.Error())
	}
	return ts
}

// parseDisclose compiles the list. RE2 has no lookahead, so (?= becomes (?:,
// which matches the same bodies (only the span differs).
func parseDisclose(list string) []discloseTerm {
	var out []discloseTerm
	for _, ln := range strings.Split(list, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") || ln == `\bfigaro\b` {
			continue
		}
		re, err := regexp.Compile("(?i)" + strings.ReplaceAll(ln, "(?=", "(?:"))
		if err != nil {
			panic(fmt.Sprintf("%s: %q: %v", EnvList, ln, err))
		}
		out = append(out, discloseTerm{ln, re})
	}
	return out
}

// TestList is a stand-in deployment list for tests (synthetic names only).
const TestList = "# a test deployment list\n\\bhubnode\\b\n\\bwidgetbox\\b\n\\bteamnotes\\b\n" +
	"\\b[0-9a-f]{8}(?:[0-9a-f]{24})?\\b(?=.{0,40}\\b(aria|seat|figaro)\\b)\n"

// SetTermsForTest replaces the terms with list (a test's stand-in for the
// deployment's list) and returns the restore func.
func SetTermsForTest(list string) func() {
	old := discloseTerms
	discloseTerms = terms{list: parseDisclose(list), deployed: true}
	return func() { discloseTerms = old }
}

// Disclosure returns why body may not go to GHE ("" when it is clean).
func Disclosure(body string) string {
	if !discloseTerms.deployed {
		return fmt.Sprintf("no internal-names list (%s unset): forge text is refused until the deployment supplies one", EnvList)
	}
	for _, t := range discloseTerms.list {
		if m := t.re.FindString(body); m != "" {
			return fmt.Sprintf("body names an internal term %q (rule %s): GHE text may name figaro and nothing else internal; rephrase in broadly known terms", m, t.src)
		}
	}
	return ""
}
