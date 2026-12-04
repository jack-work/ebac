package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// errHelp: the verb's usage was printed on request (-h, --help); run exits 0 on it (#146).
var errHelp = errors.New("help printed")

// isHelpArg: a help flag in a verb's positional slot (split <parent>, adopt <n>).
func isHelpArg(s string) bool {
	switch s {
	case "-h", "-help", "--h", "--help":
		return true
	}
	return false
}

// splitFlagSet defines every 'issue split' flag; cmdSplit parses with it and usage renders it.
func splitFlagSet(kids *[]string, live *string) *flag.FlagSet {
	fs := flag.NewFlagSet("split", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Func("child-file", "JSON object of one child: summary, delivers and every leaf key (why, approach, files, needs, verify, mutation, must_not_break, size, risks); repeatable, at least two", func(s string) error { *kids = append(*kids, s); return nil })
	fs.StringVar(live, "live-change", "", "yes|no for every child that does not set live_change itself (a live child also carries repro, verify and risks)")
	return fs
}

// adoptFlagSet defines every 'issue adopt' flag; cmdAdopt parses with it and usage renders it.
func adoptFlagSet(spec *string) *flag.FlagSet {
	fs := flag.NewFlagSet("adopt", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(spec, "spec", "", "JSON object: the praxis group (file)")
	return fs
}

// verbHelp is the synopsis and one worked example of each verb with flags; the flag list itself is rendered from the
// very FlagSet the verb parses with, so a flag defined there cannot be missing from its usage.
var verbHelp = map[string]struct{ synopsis, note, example string }{
	"new": {
		"praxis issue new --topic T --k K --n N [--parent P] --summary S --delivers D --live-change yes|no [flags]",
		"",
		"praxis issue new --topic 'Effort ledger live' --k 2 --n 3 --parent 1476 --summary 'cap the live pick' " +
			"--delivers 'a capped pick' --live-change yes --repro-file repro.md --why 'picks are unbounded' --approach 'cap in pick()' " +
			"--file 'src/pick.rs: the cap' --needs none --verify 'cargo test -p effort -- pick::' --mutation 'drop the cap; pick:: fails; revert' " +
			"--must-not-break 'golden picks.json' --size 'about 40 lines, 1 code file' --risk 'a slow pick'",
	},
	"split": {
		"praxis issue split <parent> --live-change no --child-file c1.json --child-file c2.json [--child-file ...]",
		"",
		"praxis issue split 1476 --live-change no --child-file docs.json --child-file code.json  " +
			"(docs.json: {\"summary\": \"docs first\", \"delivers\": \"the docs\", \"why\": ..., \"approach\": ..., \"files\": [...], " +
			"\"needs\": [\"none\"], \"verify\": [...], \"mutation\": ..., \"must_not_break\": [...], \"size\": ..., \"risks\": [...]})",
	},
	"adopt": {
		"praxis issue adopt <n> --spec FILE",
		"A REPAIR TOOL: writes the whole praxis group from FILE, any status, with NO transition check\n" +
			"(the standard's validator still runs). Move a status with status, done or split instead.",
		"praxis issue adopt 1300 --spec praxis-1300.json",
	},
}

// asksHelp: the verb's own flag parse answers flag.ErrHelp (a help flag in split/adopt's positional slot counts);
// parsing only, nothing runs.
func asksHelp(verb string, rest []string) bool {
	var fs *flag.FlagSet
	switch verb {
	case "new":
		fs = newFlagSet(&newFlags{})
	case "split", "adopt":
		if len(rest) == 0 {
			return false
		}
		if isHelpArg(rest[0]) {
			return true
		}
		if verb == "split" {
			fs = splitFlagSet(new([]string), new(string))
		} else {
			fs = adoptFlagSet(new(string))
		}
		rest = rest[1:]
	default:
		return false
	}
	return errors.Is(fs.Parse(rest), flag.ErrHelp)
}

// usage renders a verb's help: synopsis, every flag the verb defines (name, argument, meaning), one example.
func usage(verb string) string {
	var fs *flag.FlagSet
	switch verb {
	case "new":
		fs = newFlagSet(&newFlags{})
	case "split":
		fs = splitFlagSet(new([]string), new(string))
	case "adopt":
		fs = adoptFlagSet(new(string))
	default:
		return ""
	}
	h := verbHelp[verb]
	var b strings.Builder
	fmt.Fprintf(&b, "usage: %s\n\n", h.synopsis)
	if h.note != "" {
		fmt.Fprintf(&b, "%s\n\n", h.note)
	}
	b.WriteString("flags:\n")
	fs.VisitAll(func(f *flag.Flag) {
		arg, meaning := flag.UnquoteUsage(f)
		if arg == "" {
			arg = "value"
		}
		fmt.Fprintf(&b, "  --%s %s\n        %s\n", f.Name, arg, meaning)
	})
	// #146b: every verb takes --repo (taken before the verb's own flags parse, so it is not in fs).
	fmt.Fprintf(&b, "  --repo owner/name\n        the repository (else PRAXIS_REPO; one is required, there is no default)\n")
	fmt.Fprintf(&b, "\nexample:\n  %s\n", h.example)
	return b.String()
}
