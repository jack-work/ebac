package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"
)

// errNoRepo: neither --repo nor PRAXIS_REPO named the repository (#146b: the installed default is gone).
var errNoRepo = errors.New("no repository: pass --repo owner/name or set PRAXIS_REPO (there is no default)")

// takeRepo removes --repo owner/name (or --repo=owner/name, single dash too) from a verb's arguments and returns
// the value; "" when absent. A separate value starting with '-' is refused like any other flag value (#146b).
func takeRepo(args []string) (string, []string, error) {
	repo := ""
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "repo" {
			rest = append(rest, a)
			continue
		}
		if !hasValue {
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("%s takes a value: owner/name", a)
			}
			if err := dashValue(a, args[i+1]); err != nil {
				return "", nil, err
			}
			i++
			value = args[i]
		}
		if value == "" {
			return "", nil, fmt.Errorf("%s takes a value: owner/name", flagName(a))
		}
		repo = value
	}
	return repo, rest, nil
}

// refuseDashValues: a non-bool flag of fs given as '-name value' or '--name value' whose value starts with '-' is a
// flag typed where a value belongs ('--summary -h'): refused, naming the '=' form for a value that really starts with
// '-'. Nothing is parsed or written; fs nil (an unknown verb) checks nothing.
func refuseDashValues(fs *flag.FlagSet, args []string) error {
	if fs == nil {
		return nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return nil
		}
		if !strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
			continue
		}
		f := fs.Lookup(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"))
		if f == nil || isBoolFlag(f) || i+1 >= len(args) {
			continue
		}
		if err := dashValue(a, args[i+1]); err != nil {
			return err
		}
		i++ // the value
	}
	return nil
}

func dashValue(flagArg, value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s takes a value, but the next argument %q starts with '-': write %s=%s if that is the value",
			flagArg, value, flagArg, value)
	}
	return nil
}

func flagName(a string) string {
	name, _, _ := strings.Cut(a, "=")
	return name
}

func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// verbFlagSet is the FlagSet a verb parses with (nil for an unknown verb).
func verbFlagSet(verb string) *flag.FlagSet {
	switch verb {
	case "new":
		return newFlagSet(&newFlags{})
	case "split":
		return splitFlagSet(new([]string), new(string))
	case "adopt":
		return adoptFlagSet(new(string))
	case "status", "done":
		return prsFlagSet(new([]int))
	case "confess":
		return confessFlagSet(&confessFlags{})
	}
	return nil
}
