package praxis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Testing standard (validators, PUBLIC repo): the leaf rule runs against a SHAPE-verbatim copy of a live
// record (testdata/shape: every key, list and length kept, values replaced) here, and against the
// VERBATIM live records in the private fleet: its flake check sets PRAXIS_LIVE_DIR to a directory of
// <form>.praxis.json (the form's praxis group as `figaro form -j` prints it), <form>.source (where and
// when it was copied) and <form>.want (the leaf keys it lacks, comma-separated, "" for none).
func TestLiveRecordsAgainstTheLeafRule(t *testing.T) {
	dirs := []string{filepath.Join("testdata", "shape")}
	if d := os.Getenv("PRAXIS_LIVE_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	n := 0
	for _, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.praxis.json"))
		if dir != dirs[0] && len(files) == 0 {
			t.Errorf("PRAXIS_LIVE_DIR %s holds no *.praxis.json: the live check would pass empty", dir)
		}
		for _, f := range files {
			n++
			checkLiveRecord(t, strings.TrimSuffix(f, ".praxis.json"))
		}
	}
	if n == 0 {
		t.Fatal("no records: testdata/shape is empty")
	}
}

func checkLiveRecord(t *testing.T, base string) {
	t.Helper()
	form := filepath.Base(base)
	if _, err := os.Stat(base + ".source"); err != nil {
		t.Errorf("%s: no .source beside it (a live fixture names where it was copied from)", form)
	}
	w, err := os.ReadFile(base + ".want")
	if err != nil {
		t.Errorf("%s: no .want beside it", form)
		return
	}
	var missing []string
	for _, k := range strings.Split(strings.TrimSpace(string(w)), ",") {
		if k = strings.TrimSpace(k); k != "" {
			missing = append(missing, k)
		}
	}
	b, err := os.ReadFile(base + ".praxis.json")
	if err != nil {
		t.Fatal(err)
	}
	var px map[string]any
	if err := json.Unmarshal(b, &px); err != nil {
		t.Fatalf("%s: %v", form, err)
	}
	is, err := FromForm(map[string]any{"praxis": px})
	if err != nil {
		t.Fatalf("%s: %v", form, err)
	}
	// the sync's re-render never refuses an existing issue for the leaf sections
	if err := Validate(is, nil); err != nil {
		t.Errorf("%s: re-render refused: %v", form, err)
	}
	if got := leafMissing(is); !reflect.DeepEqual(got, orderLike(missing)) {
		t.Errorf("%s: leafMissing = %v, want %v", form, got, orderLike(missing))
	}
	err = ValidateUpdate(is, nil)
	if len(missing) == 0 {
		if err != nil {
			t.Errorf("%s: a complete leaf refused: %v", form, err)
		}
		return
	}
	// adopting it as it stands is refused, naming each missing section
	if r := rule(err); r != RuleLeafIncomplete {
		t.Errorf("%s: adopt as is: rule %q, want %q", form, r, RuleLeafIncomplete)
		return
	}
	for _, k := range missing {
		if !strings.Contains(err.Error(), k) {
			t.Errorf("%s: refusal %q does not name %s", form, err, k)
		}
	}
}

// orderLike puts keys in LeafKeys order (the order leafMissing reports).
func orderLike(keys []string) []string {
	set := map[string]bool{}
	for _, k := range keys {
		set[k] = true
	}
	var out []string
	for _, k := range LeafKeys {
		if set[k] {
			out = append(out, k)
		}
	}
	return out
}
