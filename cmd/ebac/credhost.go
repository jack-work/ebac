package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/jack-work/ebac/internal/form"
	"github.com/jack-work/ebac/sdk/forge"
)

const hostPlaceholder = "YOUR-FORGE-HOST"

func configureCredHost() {
	host, help := form.TrustedConfig().CredHost(), ""
	if host == "" {
		help = credHostHelp(form.TrustedPath)
	}
	forge.SetCredHost(host, help)
}

func missingConfig() error {
	host := forge.CredHost()
	if err := forge.CheckForgeHost(host); err != nil {
		return err
	}
	fmt.Printf("nothing missing: forge host %s\n", host)
	return nil
}

func credHostHelp(path string) string {
	trusted := map[string][]string{"forge_hosts": {hostPlaceholder}}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		line, _ := json.Marshal(trusted)
		return fmt.Sprintf(`put your forge host in %s: "trusted": %s`, path, line)
	}
	file, _ := json.Marshal(map[string]any{"trusted": trusted, "budget": map[string]any{"credentials": builtInBudget(hostPlaceholder).Credentials}})
	return fmt.Sprintf("there is no %s: write this line to it, or to %s, with your forge host in both places: %s", path, form.UserTrustedPath(), file)
}
