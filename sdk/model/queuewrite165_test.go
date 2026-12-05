package model

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// #165: queue_write comes from the trusted config only. A form-held grant that differs is replaced and named; a form
// with none is not named; no trusted grant leaves none even when the form carries one. RED if Apply reads the form's
// grant again, stops naming it, or names a nil.
func TestQueueWriteIsTrustedOnly(t *testing.T) {
	const ours, evil = "@0000000000000000000000000000e663", "@00000000000000000000000000000bad"
	trusted := Authority{Source: SourceGHCache, QueueWrite: &QueueWrite{Forms: []string{ours}}}
	for _, tc := range []struct {
		name    string
		form    *QueueWrite
		a       Authority
		named   bool
		applied []string // nil: no grant after Apply
	}{
		{"form differs (a seat widened it)", &QueueWrite{Forms: []string{ours, evil}}, trusted, true, []string{ours}},
		{"form equal", &QueueWrite{Forms: []string{ours}}, trusted, false, []string{ours}},
		{"form has none", nil, trusted, false, []string{ours}},
		{"no trusted grant, form has one", &QueueWrite{Forms: []string{evil}}, Authority{Source: SourceGHCache}, true, nil},
		{"no trusted grant, form has none", nil, Authority{Source: SourceGHCache}, false, nil},
	} {
		w := &Critic{Source: SourceGHCache, QueueWrite: tc.form}
		ign := tc.a.Apply(w)
		if slices.Contains(ign, "queue_write") != tc.named {
			t.Errorf("%s: ignored %v, want queue_write named %v", tc.name, ign, tc.named)
		}
		var got []string
		if w.QueueWrite != nil {
			got = w.QueueWrite.Forms
		}
		if !slices.Equal(got, tc.applied) || (tc.applied == nil) != (w.QueueWrite == nil) {
			t.Errorf("%s: grant after Apply %+v, want %v", tc.name, w.QueueWrite, tc.applied)
		}
	}
	// The applied grant is a copy: editing the critic's never reaches the trusted config.
	w := &Critic{Source: SourceGHCache}
	trusted.Apply(w)
	w.QueueWrite.Forms[0] = evil
	if trusted.QueueWrite.Forms[0] != ours {
		t.Fatalf("Apply shares the trusted slice: %v", trusted.QueueWrite.Forms)
	}
	if a := AuthorityOf(&Critic{QueueWrite: &QueueWrite{Forms: []string{ours}}}); a.QueueWrite == nil || !slices.Equal(a.QueueWrite.Forms, []string{ours}) {
		t.Fatalf("AuthorityOf drops the grant: %+v", a.QueueWrite)
	}
}

// Allows admits exactly the listed form ids. RED if it admits an unlisted id, the empty id, or a nil grant.
func TestQueueWriteAllows(t *testing.T) {
	q := &QueueWrite{Forms: []string{"@0000000000000000000000000000e663"}}
	if !q.Allows("@0000000000000000000000000000e663") {
		t.Fatal("the listed form refused")
	}
	for _, f := range []string{"@0000000000000000000000000000e664", "", "@0000000000000000000000000000E663", "@0000000000000000000000000000e66"} {
		if q.Allows(f) {
			t.Errorf("unlisted %q allowed", f)
		}
	}
	var none *QueueWrite
	if none.Allows("@0000000000000000000000000000e663") {
		t.Error("a nil grant allowed a form")
	}
}

// The entry key is two words derived from the praxis id (literal oracles computed outside ebac with sha256sum: bytes
// 0x27,0xd6 and 0xd4,0x07), stable across calls, and always matches the queue contract's key shape. RED if the
// derivation changes (a replay would name another entry) or a word leaves the contract shape.
func TestQueueEntryKeyIsTwoWordsFromThePraxisID(t *testing.T) {
	for id, want := range map[string]string{"000000000001": "queue.burrow-walnut", "0123456789ab": "queue.velvet-arbor"} {
		if got := QueueEntryKey(id); got != want {
			t.Errorf("QueueEntryKey(%s) = %s, want %s", id, got, want)
		}
	}
	if len(queueWords) != 256 {
		t.Fatalf("%d words", len(queueWords))
	}
	seen := map[string]bool{}
	word := regexp.MustCompile(`^[a-z]+$`)
	for i, w := range queueWords {
		if !word.MatchString(w) || seen[w] {
			t.Errorf("word %d %q: not lowercase letters, or repeated", i, w)
		}
		seen[w] = true
	}
	for _, id := range []string{"000000000001", "ffffffffffff", "a1b2c3d4e5f6"} {
		if k := QueueEntryKey(id); !QueueEntryKeyRe.MatchString(k) || strings.Count(k, "-") != 1 {
			t.Errorf("%s -> %s: not the contract shape", id, k)
		}
	}
}

// The key shape admits two hyphenated lowercase words only (contract v0). RED if the pattern loosens.
func TestQueueEntryKeyShape(t *testing.T) {
	for k, ok := range map[string]bool{
		"queue.burrow-walnut": true, "queue.a-b": true,
		"queue.burrow-walnut-x": false, "queue.Burrow-walnut": false, "queue.burrow2-walnut": false, "queue.burrow": false,
		"queue.": false, "queue.x.y": false, "queue.burrow_walnut": false, "burrow-walnut": false, "queue.-walnut": false, "queue.burrow-": false,
	} {
		if QueueEntryKeyRe.MatchString(k) != ok {
			t.Errorf("%q: match %v, want %v", k, !ok, ok)
		}
	}
	if QueueEntryPraxisID(json.RawMessage(`{"praxis_id":"000000000001","kind":"work"}`)) != "000000000001" ||
		QueueEntryPraxisID(json.RawMessage(`"x"`)) != "" || QueueEntryPraxisID(json.RawMessage(`{}`)) != "" {
		t.Error("QueueEntryPraxisID")
	}
}

// #165b: the grant's Alert role comes with it from the trusted config (a form's differing alert is named). RED if
// Apply drops or keeps a form's alert.
func TestQueueWriteAlertIsTrusted(t *testing.T) {
	const form = "@0000000000000000000000000000e663"
	trusted := Authority{Source: SourceGHCache, QueueWrite: &QueueWrite{Forms: []string{form}, Alert: "@0000000a"}}
	w := &Critic{Source: SourceGHCache, QueueWrite: &QueueWrite{Forms: []string{form}, Alert: "@0000000b"}}
	ign := trusted.Apply(w)
	if w.QueueWrite == nil || w.QueueWrite.Alert != "@0000000a" || !slices.Contains(ign, "queue_write") {
		t.Fatalf("after Apply %+v, ignored %v", w.QueueWrite, ign)
	}
}
