package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/internal/poll"
	"github.com/jack-work/ebac/sdk/forge"
	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/trigger"
)

const (
	hostPlaceholder     = "YOUR-FORGE-HOST"
	operatorPlaceholder = "8:orgid:YOUR-DIRECTORY-ID"
)

func configureDeployment() {
	t := form.TrustedConfig()
	help := missingHelp(form.TrustedPath, t.CredHost() == "", t.OperatorSender == "")
	trigger.SetOperator(t.OperatorSender, help)
	if t.CredHost() != "" {
		help = ""
	}
	forge.SetCredHost(t.CredHost(), help)
}

func missingConfig(critics func() ([]*model.Critic, error)) error {
	if err := placeholderLeft(form.TrustedPath); err != nil {
		return err
	}
	t := form.TrustedConfig()
	needOperator := t.OperatorSender == ""
	if needOperator {
		if ws, err := critics(); err != nil {
			fmt.Fprintf(os.Stderr, "ebac: cannot list the critics, so operator_sender is taken as needed: %v\n", err)
		} else {
			needOperator = slices.ContainsFunc(ws, func(w *model.Critic) bool { return !w.Runtime.Archived && poll.CheckOperator(w) != nil })
		}
	}
	if help := missingHelp(form.TrustedPath, t.CredHost() == "" && !allAnonymous(t), needOperator); help != "" {
		return errors.New(help)
	}
	fmt.Println("nothing missing")
	return nil
}

func placeholderLeft(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, p := range []string{hostPlaceholder, operatorPlaceholder} {
		if strings.Contains(string(raw), p) {
			return fmt.Errorf("%s still says %s: put your own value there, everywhere it stands", path, p)
		}
	}
	return nil
}

func allAnonymous(t model.Trusted) bool {
	return len(t.ForgeHosts) > 0 && !slices.ContainsFunc(t.ForgeHosts, func(h string) bool { return t.CredOf(h) != model.CredAnonymous })
}

func missingHelp(path string, host, operator bool) string {
	trusted, what := map[string]any{}, ""
	if host {
		trusted["forge_hosts"] = []string{hostPlaceholder}
		what += "; forge_hosts is the host your GitHub critics read"
	}
	if operator {
		trusted["operator_sender"] = operatorPlaceholder
		what += "; operator_sender is your own Teams sender id, leave it out if no critic reads Teams"
	}
	if len(trusted) == 0 {
		return ""
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf(`add to %s, with your own values%s: "trusted": %s`, path, what, model.MustJSON(trusted))
	}
	line := model.MustJSON(map[string]any{"trusted": trusted, "budget": map[string]any{"credentials": builtInBudget(hostPlaceholder).Credentials}})
	return fmt.Sprintf("there is no %s: write this line to it, or to %s, with your own values%s: %s", path, form.UserTrustedPath(), what, line)
}
