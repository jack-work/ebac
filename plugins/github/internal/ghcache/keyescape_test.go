package ghcache

import (
	"encoding/json"
	"strings"
	"testing"
)

// dottedKey is the first object key in raw that holds a dot (figaro >= 0.103.2
// refuses one under system or runtime), or "".
func dottedKey(t *testing.T, raw []byte) string {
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

// RED before this change: an unconfirmed (whole) entity carrying the cache-lost alarm
// is written into the runtime state with the member alarms/cache-lost.cache,
// which figaro 0.103.2 refuses (12-09 01:44Z: one issue entity looped
// cache-lost every 15-30 s). GREEN: no key of the runtime line holds a dot,
// and the line reads back to the same alarms, conflicts, tries and episodes.
func TestWholeEntityRuntimeLineHasNoDottedKey(t *testing.T) {
	e := Entity{Kind: "issue", Repo: "acme/widget", N: 7001, CacheHash: "abc123", unconfirmed: true,
		Alarms: map[string]Alarm{
			AlarmCacheLost + ".cache":            {Detail: "lost"},
			AlarmConflict + "." + FieldBodyAlarm: {Detail: "body"},
			AlarmUnmapped + "." + pbField:        {Detail: "pb"},
			"odd~key.with.dots~d":                {Detail: "tilde"},
		},
		Conflicts: map[string]json.RawMessage{"prbody-a.b": json.RawMessage(`{"z":1,"x.y":1}`)},
		Tries:     map[string]int{"prbody-a.b": 2},
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if p := dottedKey(t, raw); p != "" {
		t.Fatalf("runtime line names the dotted member %q (refused by figaro >= 0.103.2): %s", p, raw)
	}
	var back Entity
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.unconfirmed {
		t.Fatalf("read back as confirmed: %s", raw)
	}
	for k, a := range e.Alarms {
		if back.Alarms[k].Detail != a.Detail {
			t.Fatalf("alarm %q: got %+v (all %v)", k, back.Alarms[k], back.Alarms)
		}
	}
	if back.Tries["prbody-a.b"] != 2 || string(back.Conflicts["prbody-a.b"]) != `{"z":1,"x.y":1}` {
		t.Fatalf("tries/conflicts not restored: %v %s", back.Tries, back.Conflicts["prbody-a.b"])
	}
}

// A whole line written before the escape (dotted keys, no "~") still reads.
func TestWholeEntityPreEscapeLineReads(t *testing.T) {
	raw := []byte(`{"kind":"issue","repo":"acme/widget","n":1,"cache_hash":"h","alarms":{"cache-lost.cache":{"detail":"old"}}}`)
	var e Entity
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	if e.Alarms["cache-lost.cache"].Detail != "old" {
		t.Fatalf("pre-escape alarm lost: %v", e.Alarms)
	}
}

// An index line (confirmed entity) is unchanged by the escape.
func TestIndexLineUnchanged(t *testing.T) {
	e := Entity{Kind: "issue", Repo: "acme/widget", N: 7, Alarms: map[string]Alarm{"cache-lost.cache": {}}}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "~") || strings.Contains(string(raw), "alarms") {
		t.Fatalf("index line changed: %s", raw)
	}
}

// RED before this change: a whole line written before the escape whose
// keys hold a literal "~d"/"~t" (comment client keys are free) was unescaped
// anyway: "c~d1" became "c.1" and collided with a real "c.1". GREEN: an
// unmarked line reads verbatim; a marked one round-trips both keys.
func TestEscapeOnlyMarkedLines(t *testing.T) {
	legacy := []byte(`{"kind":"issue","repo":"acme/widget","n":1,"cache_hash":"h","comment_new":{"c~d1":{"state":"created","at":"2026-12-08T00:00:00Z"},"c.1":{"state":"creating","at":"2026-12-08T00:00:00Z"},"x~t":{"state":"refused","at":"2026-12-08T00:00:00Z"}}}`)
	var l Entity
	if err := json.Unmarshal(legacy, &l); err != nil {
		t.Fatal(err)
	}
	if len(l.CommentNew) != 3 || l.CommentNew["c~d1"] == nil || l.CommentNew["c~d1"].State != "created" || l.CommentNew["c.1"].State != "creating" || l.CommentNew["x~t"] == nil {
		t.Fatalf("legacy line renamed: %v", l.CommentNew)
	}
	e := Entity{Kind: "issue", Repo: "acme/widget", N: 2, CacheHash: "h", unconfirmed: true,
		CommentNew: map[string]*CommentNew{"c~d1": {State: "created"}, "c.1": {State: "creating"}, "x~t": {State: "refused"}}}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), `{"key_esc":1,`) {
		t.Fatalf("escaped line not marked: %s", raw)
	}
	if p := dottedKey(t, raw); p != "" {
		t.Fatalf("dotted member %q: %s", p, raw)
	}
	var back Entity
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.CommentNew) != 3 || back.CommentNew["c~d1"].State != "created" || back.CommentNew["c.1"].State != "creating" || back.CommentNew["x~t"].State != "refused" {
		t.Fatalf("marked line lost a key: %v (%s)", back.CommentNew, raw)
	}
}
