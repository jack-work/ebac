package model

import (
	"bytes"
	"encoding/json"
	"strings"
)

// figaro >= 0.103.2 refuses a dot in any member name under system or runtime
// ("reads as a path once the form is exported; nest it instead"), and ebac's
// runtime is written under system.ebac.runtime on every critic form. Its maps
// are keyed by free text from upstreams: PR origins, sha ranges (band_hub
// desc "<sha>...<sha>"), hostnames, versions, alarm names. These helpers
// escape every object key ("~" -> "~t", "." -> "~d", reversible; a key with
// neither is unchanged) and mark the escaped object (key_esc:1) so a reader
// unescapes only what was escaped. The form store applies them to the
// runtime it writes (internal/form EbacState); the plugin protocol is not
// escaped.

// KeyEscVersion is the key_esc marker value of an escaped object.
const KeyEscVersion = 1

var (
	keyEscaper   = strings.NewReplacer("~", "~t", ".", "~d")
	keyUnescaper = strings.NewReplacer("~d", ".", "~t", "~")
)

// EscapeKeys rewrites every object key in raw (any depth) so none holds a dot.
func EscapeKeys(raw []byte) ([]byte, error) { return mapKeys(raw, keyEscaper.Replace) }

// UnescapeKeys reverses EscapeKeys.
func UnescapeKeys(raw []byte) ([]byte, error) { return mapKeys(raw, keyUnescaper.Replace) }

// MarkEscaped prepends the key_esc member to an escaped object.
func MarkEscaped(b []byte) []byte {
	b = bytes.TrimSpace(b)
	if len(b) < 2 || b[0] != '{' {
		return b
	}
	head := []byte(`{"key_esc":1`)
	if bytes.Equal(b, []byte("{}")) {
		return append(head, '}')
	}
	return append(append(head, ','), b[1:]...)
}

// EscapedVersion is raw's key_esc marker (0: none, or raw is not an object).
func EscapedVersion(raw []byte) int {
	var probe struct {
		Esc int `json:"key_esc"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return 0
	}
	return probe.Esc
}

func mapKeys(raw []byte, f func(string) string) ([]byte, error) {
	if !bytes.ContainsAny(raw, `.~\`) { // a key may spell its dot as \u002e
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out bytes.Buffer
	if err := copyValue(dec, &out, f); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// copyValue copies one JSON value token by token, renaming each object key
// with f: member order and every value stay as written.
func copyValue(dec *json.Decoder, out *bytes.Buffer, f func(string) string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		closing := byte('}')
		if t == '[' {
			closing = ']'
		}
		out.WriteByte(byte(t))
		for first := true; dec.More(); first = false {
			if !first {
				out.WriteByte(',')
			}
			if t == '{' {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string)
				kb, err := json.Marshal(f(k))
				if err != nil {
					return err
				}
				out.Write(kb)
				out.WriteByte(':')
			}
			if err := copyValue(dec, out, f); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		out.WriteByte(closing)
		return nil
	case json.Number:
		out.WriteString(t.String())
		return nil
	}
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	out.Write(b)
	return nil
}
