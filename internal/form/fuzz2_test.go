package form

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/jack-work/ebac/sdk/model"
)

func objOf(b []byte) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	return json.RawMessage(b)
}

func FuzzMergeCriticThreeWay(f *testing.F) {
	c := `{"name":"keel-x","source":"keel-threads","every_sec":300}`
	f.Add([]byte(c), []byte(`{"name":"keel-x","source":"keel-threads","every_sec":600}`), []byte(`{"name":"keel-x","source":"keel-threads","every_sec":300,"note":"hand"}`))
	f.Add([]byte(c), []byte(c), []byte(`{}`))
	f.Add([]byte(c), []byte(c), []byte(`null`))
	f.Add([]byte(c), []byte(`{"name":"keel-x","a":1}`), []byte(`{"name":"keel-x","a":2}`))
	f.Fuzz(func(t *testing.T, base, mine, theirs []byte) {
		b, m, th := objOf(base), objOf(mine), objOf(theirs)
		if b == nil || m == nil || th == nil {
			return
		}
		if _, err := model.CheckCriticKey(m); err != nil {
			return
		}
		out, conflicts, err := mergeCritic(b, m, th)
		if err != nil {
			return
		}
		var o, tm, mm, bm map[string]json.RawMessage
		if json.Unmarshal(out, &o) != nil {
			t.Fatalf("merge produced non-object %s", out)
		}
		json.Unmarshal(th, &tm)
		json.Unmarshal(m, &mm)
		json.Unmarshal(b, &bm)
		if w, err := model.CheckCriticKey(out); err != nil || w.Name == "" {
			if w2, err2 := model.CheckCriticKey(th); err2 == nil && w2.Name != "" {
				t.Fatalf("merge of a named critic produced an unusable one: %s (%v)", out, err)
			}
		}
		for k, v := range o {
			cv := canon(v)
			if !bytes.Equal(cv, canon(tm[k])) && !bytes.Equal(cv, canon(mm[k])) {
				t.Fatalf("key %q = %s is neither the form's nor the round's value", k, v)
			}
		}
		for _, k := range conflicts {
			if !bytes.Equal(canon(o[k]), canon(tm[k])) {
				t.Fatalf("conflict on %q did not keep the form's value", k)
			}
			if bytes.Equal(canon(mm[k]), canon(bm[k])) || bytes.Equal(canon(tm[k]), canon(bm[k])) {
				t.Fatalf("%q reported as a conflict but only one side changed it", k)
			}
		}
		if bytes.Equal(canonObj(b), canonObj(th)) && !bytes.Equal(canonObj(out), canonObj(m)) {
			t.Fatalf("form unchanged since base, yet the round's critic was not saved whole:\nbase %s\nmine %s\nout  %s", b, m, out)
		}
		if bytes.Equal(canonObj(b), canonObj(m)) && !bytes.Equal(canonObj(out), canonObj(th)) {
			t.Fatalf("round changed nothing, yet the form's value was not kept:\nbase %s\nform %s\nout  %s", b, th, out)
		}
	})
}

func canonObj(v json.RawMessage) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(v, &m) != nil {
		return v
	}
	out := map[string]any{}
	for k, x := range m {
		out[k] = json.RawMessage(canon(x))
	}
	b, _ := json.Marshal(out)
	return canon(b)
}

func FuzzGuardItemsKeepsImmutableFields(f *testing.F) {
	f.Add([]byte(`{"m1":{"at":"t","url":"u","kind":"k","body":"b"}}`), []byte(`{"m1":{"at":"T","url":"u","kind":"k","body":"B","edited_at":"e"},"m2":{"at":"n"}}`))
	f.Add([]byte(`{"m1":{"at":"t"}}`), []byte(`{"m1":null}`))
	f.Add([]byte(`{"m1":null}`), []byte(`{"m1":{"at":"t"}}`))
	f.Add([]byte(`[]`), []byte(`{}`))
	f.Fuzz(func(t *testing.T, was, now []byte) {
		cur := map[string]json.RawMessage{"inbox": was}
		set := map[string]json.RawMessage{"inbox": json.RawMessage(append([]byte(nil), now...))}
		before := GuardRefused.Load()
		if bytes.ContainsAny(was, "<>&\u2028\u2029") || bytes.ContainsAny(now, "<>&\u2028\u2029") {
			t.Skip()
		}
		n, paths := guardItems(cur, set)
		if n != len(paths) || GuardRefused.Load()-before != int64(n) {
			t.Fatalf("counted %d, %d paths, counter moved %d", n, len(paths), GuardRefused.Load()-before)
		}
		var w, x map[string]map[string]json.RawMessage
		if json.Unmarshal(was, &w) != nil || json.Unmarshal(set["inbox"], &x) != nil {
			return
		}
		for id, item := range x {
			old, held := w[id]
			if !held || item == nil || old == nil {
				continue
			}
			for fld, v := range old {
				if itemEditable[fld] {
					continue
				}
				if !bytes.Equal(canon(item[fld]), canon(v)) {
					t.Fatalf("item %s field %s changed from %s to %s", id, fld, v, item[fld])
				}
			}
			for fld := range item {
				if _, was := old[fld]; !was && !itemEditable[fld] {
					t.Fatalf("item %s grew field %s", id, fld)
				}
			}
		}
	})
}

func FuzzCheckCriticKey(f *testing.F) {
	f.Add([]byte(`{"name":"k"}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"name":""}`))
	f.Add([]byte(`{"name":"k","source":"keel-threads","keel":{"repo":"a/b","paths":["*/*"]}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		w, err := model.CheckCriticKey(raw)
		if err != nil {
			return
		}
		if w.Name == "" {
			t.Fatalf("accepted a nameless critic %s", raw)
		}
		b, err := json.Marshal(w)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		w2, err := model.CheckCriticKey(b)
		if err != nil || w2.Name != w.Name {
			t.Fatalf("round trip lost the critic: %v", err)
		}
		_ = w.SourceName()
		_ = w.Interval()
		_ = w.AlertTarget()
		_ = w.CacheDriven()
		_ = w.PingEvery()
		_ = model.AuthorityOf(w)
		cp := *w
		model.AuthorityOf(w).Apply(&cp)
	})
}
