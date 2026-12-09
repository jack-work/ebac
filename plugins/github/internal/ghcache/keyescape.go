package ghcache

import (
	"bytes"
	"encoding/json"
	"strings"
)

// figaro >= 0.103.2 refuses a dot in a member name under system or runtime: it
// reads as a path once the form is exported ("nest it instead"). A whole
// entity (one whose first cache write is not yet read back) is written into
// the critic's runtime state, and its maps are keyed by free text: alarms by
// "<kind>.<field>" (cache-lost.cache, conflict.body, ...), conflicts, tries
// and over-bound episodes by field. So every object key of a whole entity is
// escaped on the way out and unescaped on the way in: "~" -> "~t", "." ->
// "~d". The escape is reversible and leaves a key with neither unchanged, so
// an index line and a state written before the escape read as they did. An
// entity's form cache (its own key, not under system or runtime) is not
// escaped.

var (
	keyEscaper   = strings.NewReplacer("~", "~t", ".", "~d")
	keyUnescaper = strings.NewReplacer("~d", ".", "~t", "~")
)

// keyEscVersion marks a whole line whose keys are escaped (top-level member
// key_esc): only such a line is unescaped, so a line written before the
// escape, whose keys may hold a literal "~d" or "~t" (comment client keys are
// free), reads exactly as written. After a rollback to an ebac without the
// escape, an escaped line reads its keys verbatim ("~d" stays) until its entity
// is confirmed and written as an index line.
const keyEscVersion = 1

// markEscaped prepends the key_esc member to an escaped whole line (an object).
func markEscaped(b []byte) []byte {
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

// escapeKeys rewrites every object key in raw (any depth) with keyEscaper.
func escapeKeys(raw []byte) ([]byte, error) { return mapKeys(raw, keyEscaper.Replace) }

// unescapeKeys reverses escapeKeys.
func unescapeKeys(raw []byte) ([]byte, error) { return mapKeys(raw, keyUnescaper.Replace) }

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

// copyValue copies one JSON value from dec to out token by token, renaming
// each object key with f: member order and every value are kept as written
// (a raw member, e.g. a PR body base, is compared byte for byte).
func copyValue(dec *json.Decoder, out *bytes.Buffer, f func(string) string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			out.WriteByte('{')
			for first := true; dec.More(); first = false {
				if !first {
					out.WriteByte(',')
				}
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
				if err := copyValue(dec, out, f); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil { // '}'
				return err
			}
			out.WriteByte('}')
		case '[':
			out.WriteByte('[')
			for first := true; dec.More(); first = false {
				if !first {
					out.WriteByte(',')
				}
				if err := copyValue(dec, out, f); err != nil {
					return err
				}
			}
			if _, err := dec.Token(); err != nil { // ']'
				return err
			}
			out.WriteByte(']')
		}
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
