package identity

import (
	"fmt"
	"strings"
	"testing"
)

func pool(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%032x", i+1)
	}
	return out
}

func FuzzDirectoryAuthority(f *testing.F) {
	f.Add([]byte{1, 0, 2, 1, 3, 2, 4, 3, 5, 4, 0, 1, 0})
	f.Add([]byte{1, 2, 2, 1, 0, 3, 0, 3, 0, 3})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 6 {
			t.Skip()
		}
		ids := pool(7)
		d := Directory{Forms: map[string][]string{}, Holder: map[string]string{}, Parent: map[string]string{}, Reaped: map[string]bool{}}
		i := 0
		next := func(m int) int {
			if i >= len(b) {
				return 0
			}
			v := int(b[i]) % m
			i++
			return v
		}
		for _, id := range ids {
			switch next(4) {
			case 0:
			case 1:
				d.Parent[id] = ""
			case 2:
				d.Parent[id] = ids[next(len(ids))]
			case 3:
				d.Parent[id] = "@" + ids[next(len(ids))]
			}
			if next(5) == 0 {
				d.Reaped[id] = true
			}
		}
		for n := 1 + next(3); n > 0; n-- {
			form := "@" + ids[next(len(ids))]
			role := []string{"alpha", "beta"}[next(2)]
			d.Forms[role] = append(d.Forms[role], form)
			if next(3) != 0 {
				d.Holder[form] = ids[next(len(ids))]
			}
		}
		caller, aria := ids[next(len(ids))], ids[next(len(ids))]
		role := []string{"alpha", "beta", "gamma"}[next(3)]

		form, ok, why := d.MayVerdict(caller, role)
		if ok && (form == "" || d.Holder[form] != caller || d.Reaped[caller]) {
			t.Fatalf("MayVerdict ok for %s on %s (holder %s, reaped %v)", caller, role, d.Holder[form], d.Reaped[caller])
		}
		pform, pok, _ := d.MayPost(caller, role)
		if ok && !pok {
			t.Fatalf("holder may verdict but not post")
		}
		if pok {
			if _, listed := d.Parent[caller]; !listed || d.Reaped[caller] {
				t.Fatalf("MayPost ok for a caller that is not live: %s", caller)
			}
			if d.descends(caller, d.Holder[pform]) != yes {
				t.Fatalf("MayPost ok for %s without a chain to holder %s", caller, d.Holder[pform])
			}
		}
		if !ok && why == "" {
			t.Fatalf("refusal without a reason")
		}
		if len(d.Forms[role]) > 1 && (ok || pok) {
			t.Fatalf("ambiguous role %s (%v) was resolved", role, d.Forms[role])
		}
		indep, _ := d.Independent(caller, aria)
		if indep && d.descends(caller, aria) != no {
			t.Fatalf("Independent(%s,%s) true but descends=%v", caller, aria, d.descends(caller, aria))
		}
		if caller == aria && indep {
			t.Fatalf("a caller is independent of itself")
		}
		if strings.Count(why, "\n") > 0 {
			t.Fatalf("multi-line reason %q", why)
		}
	})
}

func FuzzStampVerify(f *testing.F) {
	f.Add([]byte("0123456789abcdef0123456789abcdef"), "a", "b", "")
	f.Add([]byte("k"), "1:x;", "", "2:y;")
	f.Fuzz(func(t *testing.T, key []byte, a, b, c string) {
		if len(strings.TrimRight(string(key), "\x00")) == 0 {
			return
		}
		s := Stamp(key, a, b, c)
		if !Verify(key, s, a, b, c) || !Verify(key, strings.ToUpper(s), a, b, c) {
			t.Fatalf("a stamp does not verify")
		}
		if Verify(key, s, a+b, c) && b != "" {
			t.Fatalf("fields %q|%q|%q collide with %q|%q", a, b, c, a+b, c)
		}
		if Verify(key, s, a, b) || Verify(key, s, a, b, c, "") {
			t.Fatalf("a stamp verifies over a different field count")
		}
		if Verify(append([]byte{0}, key...), s, a, b, c) {
			t.Fatalf("a stamp verifies under another key")
		}
	})
}
