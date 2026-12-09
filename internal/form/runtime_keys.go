package form

import (
	"bytes"
	"encoding/json"

	"github.com/gluck/ebac/sdk/model"
)

// figaro >= 0.103.2 refuses a dot in any member name under system or runtime,
// and a critic's runtime (system.ebac.runtime) holds maps keyed by upstream
// text (band_hub desc "<sha>...<sha>", pr_origin URLs, children, ...). So the
// runtime is written to the form with every object key escaped and marked
// (model.EscapeKeys, model.MarkEscaped: key_esc:1 inside the runtime), and
// read back unescaped only when it carries the marker: a runtime written
// before the escape reads exactly as written. Only the form is escaped; the
// plugin protocol and the core's model.Runtime are not. After a rollback to an
// ebac without this, a marked runtime reads its escaped keys verbatim ("~d"
// stays) until it is written again: no crash, at worst a key re-learned.

// MarshalJSON writes the state with its runtime escaped and marked.
func (s EbacState) MarshalJSON() ([]byte, error) {
	type plain EbacState
	b, err := json.Marshal(plain(s))
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	rt, err := model.EscapeKeys(m["runtime"])
	if err != nil {
		return nil, err
	}
	m["runtime"] = model.MarkEscaped(rt)
	return orderedRuntimeFirst(b, m)
}

// UnmarshalJSON reads the state; a marked runtime is unescaped first.
func (s *EbacState) UnmarshalJSON(b []byte) error {
	type plain EbacState
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if rt, ok := m["runtime"]; ok && model.EscapedVersion(rt) == model.KeyEscVersion {
		un, err := model.UnescapeKeys(rt)
		if err != nil {
			return err
		}
		m["runtime"] = un
		if b, err = json.Marshal(m); err != nil {
			return err
		}
	}
	return json.Unmarshal(b, (*plain)(s))
}

// orderedRuntimeFirst re-encodes the state object with its members in the
// order json.Marshal wrote them (runtime first: the struct's order).
func orderedRuntimeFirst(orig []byte, m map[string]json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(orig))
	if _, err := dec.Token(); err != nil { // '{'
		return nil, err
	}
	out := []byte{'{'}
	first := true
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
		k := kt.(string)
		if !first {
			out = append(out, ',')
		}
		first = false
		kb, _ := json.Marshal(k)
		out = append(append(append(out, kb...), ':'), m[k]...)
	}
	return append(out, '}'), nil
}
