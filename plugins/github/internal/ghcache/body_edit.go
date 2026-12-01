package ghcache

import (
	"encoding/json"

	praxisstd "github.com/gluck/ebac/internal/praxis"
)

// #71aa RED: the render helper the tests compare with; nothing writes yet.

// renderPraxisBody renders issue n's body from its form's praxis keys.
func renderPraxisBody(raw json.RawMessage, n int) (string, error) {
	var px map[string]any
	if err := json.Unmarshal(raw, &px); err != nil {
		return "", err
	}
	is, err := praxisstd.FromForm(map[string]any{"praxis": px})
	if err != nil {
		return "", err
	}
	is.Number = n
	r, err := praxisstd.Render(is, nil)
	if err != nil {
		return "", err
	}
	return r.Body, nil
}
