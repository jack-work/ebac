package form

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gluck/ebac/sdk/model"
)

func dottedKeyIn(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var walk func(any, string) string
	walk = func(v any, at string) string {
		switch x := v.(type) {
		case map[string]any:
			for k, y := range x {
				if strings.Contains(k, ".") {
					return at + "/" + k
				}
				if p := walk(y, at+"/"+k); p != "" {
					return p
				}
			}
		case []any:
			for _, y := range x {
				if p := walk(y, at); p != "" {
					return p
				}
			}
		}
		return ""
	}
	return walk(v, "")
}

// RED on 806a5c7a: hub-mirror desc keys ("<sha>...<sha>"), PR origins (URLs)
// and version-like child keys reach system/ebac/runtime with dots, refused by
// figaro >= 0.103.2 on every round since 12-09 02:11Z (a hub mirror critic).
// GREEN: the state a critic form holds has no dotted key, its runtime is
// marked, and it reads back equal (raw members byte for byte, gh-cache's own
// ~d escape included).
func TestEbacStateWrittenWithoutDottedKeys(t *testing.T) {
	s := EbacState{Round: 3, Runtime: model.Runtime{
		PROrigin: map[string]string{"https://example.test/acme/widget/pull/7": "declared"},
		BandHub:  json.RawMessage(`{"desc":{"1111111...2222222":{"n":1}},"nodes":["a.b"]}`),
		GHCache:  json.RawMessage(`{"entities":{"widget-issue-1":{"key_esc":1,"alarms":{"cache-lost~dcache":{"detail":"x"}}}}}`),
		Children: map[string]string{"v1.2.3": "@abc"},
	}}
	raw, err := json.Marshal(map[string]any{"ebac": s})
	if err != nil {
		t.Fatal(err)
	}
	if p := dottedKeyIn(t, raw); p != "" {
		t.Fatalf("system names the dotted member %q (refused by figaro >= 0.103.2): %s", p, raw)
	}
	if !strings.Contains(string(raw), `"runtime":{"key_esc":1,`) {
		t.Fatalf("runtime not marked: %s", raw)
	}
	var back struct {
		Ebac EbacState `json:"ebac"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	r := back.Ebac.Runtime
	if back.Ebac.Round != 3 || r.PROrigin["https://example.test/acme/widget/pull/7"] != "declared" || r.Children["v1.2.3"] != "@abc" {
		t.Fatalf("state not restored: %+v", back.Ebac)
	}
	if string(r.BandHub) != string(s.Runtime.BandHub) || string(r.GHCache) != string(s.Runtime.GHCache) {
		t.Fatalf("raw members changed:\n%s\n%s", r.BandHub, r.GHCache)
	}
}

// A state written before the escape (no marker) reads exactly as written,
// literal "~d"/"~t" keys included.
func TestEbacStateUnmarkedReadsVerbatim(t *testing.T) {
	raw := []byte(`{"runtime":{"children":{"c~d1":"@a","c.1":"@b","x~t":"@c"},"band_hub":{"desc":{"a...b":1}}},"snapshot_round":2}`)
	var s EbacState
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	c := s.Runtime.Children
	if len(c) != 3 || c["c~d1"] != "@a" || c["c.1"] != "@b" || c["x~t"] != "@c" || s.Round != 2 {
		t.Fatalf("unmarked state renamed: %v (round %d)", c, s.Round)
	}
	if string(s.Runtime.BandHub) != `{"desc":{"a...b":1}}` {
		t.Fatalf("raw member changed: %s", s.Runtime.BandHub)
	}
}

// The plugin protocol is not escaped: a model.Runtime marshals as before.
func TestRuntimeWireUnchanged(t *testing.T) {
	raw, err := json.Marshal(model.Runtime{Children: map[string]string{"a.b": "@x"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"a.b"`) || strings.Contains(string(raw), "key_esc") {
		t.Fatalf("model.Runtime wire changed: %s", raw)
	}
}

// RED on db0459e6 (gpt r1 should-fix): a key whose dot is spelled \u002e (a
// plugin's raw member keeps it verbatim) skipped the walk and reached the
// form with a dot. GREEN: it is escaped like a literal dot and reads back.
func TestEbacStateEscapesUnicodeSpelledDots(t *testing.T) {
	s := EbacState{Runtime: model.Runtime{BandHub: json.RawMessage(`{"desc":{"a\u002eb":1}}`)}}
	raw, err := json.Marshal(map[string]any{"ebac": s})
	if err != nil {
		t.Fatal(err)
	}
	if p := dottedKeyIn(t, raw); p != "" {
		t.Fatalf("unicode-spelled dot reached the form as %q: %s", p, raw)
	}
	var back struct {
		Ebac EbacState `json:"ebac"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	var d struct {
		Desc map[string]int `json:"desc"`
	}
	if err := json.Unmarshal(back.Ebac.Runtime.BandHub, &d); err != nil || d.Desc["a.b"] != 1 {
		t.Fatalf("not restored: %v %s", err, back.Ebac.Runtime.BandHub)
	}
}
