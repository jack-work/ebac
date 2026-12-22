package figaro

import (
	"context"
	"errors"
	"fmt"
	"github.com/jack-work/ebac/internal/livetest"
	"strings"
	"testing"
	"time"
)

func TestLeaseTTLRenewsOnlyNearTheDeadline(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	stamp := now.Add(-30 * 24 * time.Hour)
	for _, tc := range []struct {
		name      string
		ttl       time.Duration
		expiresAt time.Time
		due       bool
	}{
		{"no lifetime yet", 0, time.Time{}, true},
		{"renewed within the hour", 30*24*time.Hour + FormLease - 10*time.Minute, now.Add(FormLease - 10*time.Minute), false},
		{"two hours since renewal", 30*24*time.Hour + FormLease - 2*time.Hour, now.Add(FormLease - 2*time.Hour), true},
		{"already overdue", 29 * 24 * time.Hour, now.Add(-24 * time.Hour), true},
	} {
		var ttlMS, expMS int64
		if tc.ttl > 0 {
			ttlMS, expMS = tc.ttl.Milliseconds(), tc.expiresAt.UnixMilli()
			if got := time.UnixMilli(expMS - ttlMS); !got.Equal(stamp) && tc.name != "already overdue" {
				t.Fatalf("%s: fixture stamp %v, want %v", tc.name, got, stamp)
			}
		}
		ttl, due := leaseTTL(now, ttlMS, expMS)
		if due != tc.due {
			t.Errorf("%s: due=%v, want %v", tc.name, due, tc.due)
			continue
		}
		if !due {
			continue
		}
		start := now
		if ttlMS > 0 {
			start = time.UnixMilli(expMS - ttlMS)
		}
		deadline := start.Add(ttl)
		if d := deadline.Sub(now); d < FormLease || d > FormLease+2*time.Second {
			t.Errorf("%s: new deadline is now+%v, want now+%v", tc.name, d, FormLease)
		}
	}
}

func TestMintPatchNamesNoSystemKey(t *testing.T) {
	p := mintPatch("ebac-x")
	if e, ok := p.Entry("name"); !ok || string(e.New) != `"ebac-x"` {
		t.Fatalf("mint patch name: %v", ok)
	}
	for _, key := range []string{"system", systemTTLKey} {
		if _, ok := p.Entry(key); ok {
			t.Errorf("mint patch names owner-held %s", key)
		}
	}
}

func TestOnlyNotFoundMeansGone(t *testing.T) {
	for _, tc := range []struct {
		err  error
		gone bool
	}{
		{errors.New(`jsonrpc error -32000: attach @ab: aria @ab not found`), true},
		{errors.New(`jsonrpc error -32000: form: xwal: unknown trunk f95682bc`), true},
		{errors.New(`dial @ab: unsupported transport scheme ""`), false},
		{errors.New(`dial unix /run/user/1000/figaro/angelus.sock: connect: connection refused`), false},
		{errors.New(`context deadline exceeded`), false},
	} {
		err := fmt.Errorf("read @ab: %w", Gone(tc.err))
		if got := errors.Is(err, ErrFormGone); got != tc.gone {
			t.Errorf("%q: gone=%v, want %v", tc.err, got, tc.gone)
		}
	}
}

func liveLease(t *testing.T, f *Figaro, id string) (ttlMS, expiresAt int64) {
	t.Helper()
	ang, err := f.Angelus()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ang.ListGlobal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resp.Figaros {
		if r.ID == id {
			return r.TTLMS, r.ExpiresAt
		}
	}
	t.Fatalf("%s not listed", id)
	return 0, 0
}

func TestLiveMintedFormCarriesARenewableLease(t *testing.T) {
	f := liveOrSkip(t)
	asEbacOrSkip(t)
	ctx := context.Background()
	id, err := f.FormNew(ctx, "ebac-livetest-lease")
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	livetest.Remove(t, f, id)

	ttl, exp := liveLease(t, f, id)
	if ttl != FormLease.Milliseconds() {
		t.Fatalf("minted ttl %dms, want %dms", ttl, FormLease.Milliseconds())
	}
	if d := time.Until(time.UnixMilli(exp)); d < FormLease-time.Minute || d > FormLease {
		t.Fatalf("minted deadline now+%v", d)
	}
	form, err := f.Form(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if form["name"] != "ebac-livetest-lease" {
		t.Errorf("name = %#v", form["name"])
	}
	if _, decoy := form[systemTTLKey]; decoy {
		t.Error("lease landed as a flat decoy key")
	}

	if renewed, err := f.RenewLease(ctx, id); err != nil || renewed {
		t.Fatalf("fresh lease renewed=%v err=%v; want a no-op", renewed, err)
	}
	if err := f.setLease(ctx, id, time.Hour); err != nil {
		t.Fatalf("shorten: %v", err)
	}
	if ttl, _ := liveLease(t, f, id); ttl != time.Hour.Milliseconds() {
		t.Fatalf("positive control: shortened ttl reads %dms", ttl)
	}
	if renewed, err := f.RenewLease(ctx, id); err != nil || !renewed {
		t.Fatalf("near-due lease renewed=%v err=%v", renewed, err)
	}
	_, exp = liveLease(t, f, id)
	if d := time.Until(time.UnixMilli(exp)); d < FormLease-time.Minute || d > FormLease+2*time.Second {
		t.Fatalf("renewed deadline now+%v, want now+%v", d, FormLease)
	}
}

func TestLiveRemovedFormIsGoneAndAnUnreachableDaemonIsNot(t *testing.T) {
	f := liveOrSkip(t)
	ctx := context.Background()
	id, err := f.FormNew(ctx, "ebac-livetest-gone")
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if _, err := NewFigaro("").Form(ctx, id); err != nil {
		t.Fatalf("positive control: fresh form unreadable: %v", err)
	}
	if err := f.FormRemove(ctx, id); err != nil {
		t.Fatalf("remove: %v", err)
	}
	_, err = NewFigaro("").Form(ctx, id)
	if !errors.Is(err, ErrFormGone) {
		t.Errorf("removed form: %v; want ErrFormGone", err)
	}
	_, err = NewFigaro("/nonexistent/angelus.sock").Form(ctx, id)
	if err == nil || errors.Is(err, ErrFormGone) {
		t.Errorf("unreachable daemon: %v; must not read as gone", err)
	}
}

// 150 children renewed together, then hourly rounds for four days through the bulk path (leaseTTLSpread): no round
// renews more than 20 of them (the broker burst bound), each is renewed once a day after the first, and no deadline
// ever comes nearer than lease/2 less one round.
func TestSpreadRenewalsStayUnderTheBurstBound(t *testing.T) {
	const lease = 48 * time.Hour
	t0 := time.Date(2026, 12, 9, 13, 26, 0, 0, time.UTC)
	type child struct {
		id   string
		exp  time.Time
		ttl  time.Duration
		last time.Time
		n    int
	}
	kids := make([]*child, 150)
	for i := range kids {
		stamp := t0.Add(-72 * time.Hour)
		kids[i] = &child{id: fmt.Sprintf("@%032x", i*7919+1), exp: t0.Add(lease), last: t0}
		kids[i].ttl = kids[i].exp.Sub(stamp)
	}
	maxRound := 0
	for h := 1; h <= 96; h++ {
		now := t0.Add(time.Duration(h) * time.Hour)
		n := 0
		for _, c := range kids {
			if left := c.exp.Sub(now); left < lease/2-time.Hour {
				t.Fatalf("hour %d: %s deadline only %v away, want >= %v", h, c.id, left, lease/2-time.Hour)
			}
			ttl, due := leaseTTLSpread(now, c.id, c.ttl.Milliseconds(), c.exp.UnixMilli(), lease)
			if !due {
				if now.Sub(c.last) > lease/2+time.Hour {
					t.Fatalf("hour %d: %s not renewed for %v", h, c.id, now.Sub(c.last))
				}
				continue
			}
			stamp := c.exp.Add(-c.ttl)
			c.ttl, c.last, c.n = ttl, now, c.n+1
			c.exp = stamp.Add(ttl)
			if d := c.exp.Sub(now); d < lease || d > lease+2*time.Second {
				t.Fatalf("hour %d: %s renewed to now+%v, want now+%v", h, c.id, d, lease)
			}
			n++
		}
		if n > maxRound {
			maxRound = n
		}
	}
	if maxRound > 20 {
		t.Fatalf("a round renewed %d children, want <= 20", maxRound)
	}
	for _, c := range kids {
		if c.n < 4 || c.n > 5 {
			t.Fatalf("%s renewed %d times in 96 h, want 4-5 (once a day)", c.id, c.n)
		}
	}
}

// A renewal that fails (the form's deadline did not move) stays due in the next round; a form with no lifetime is due.
func TestSpreadFailedRenewalStaysDue(t *testing.T) {
	const lease = 48 * time.Hour
	id := "@spread-test-form"
	period := lease / 2
	point := time.Unix(0, 0).Add(spreadPhase(id, period)).Add(10000 * period)
	last := point.Add(-time.Minute) // renewed just before its grid point
	exp := last.Add(lease)
	ttlMS := (exp.Sub(last.Add(-72 * time.Hour))).Milliseconds()
	if _, due := leaseTTLSpread(point.Add(-2*time.Second), id, ttlMS, exp.UnixMilli(), lease); due {
		t.Fatal("due before its grid point")
	}
	for _, after := range []time.Duration{time.Second, time.Hour, 2 * time.Hour} {
		if _, due := leaseTTLSpread(point.Add(after), id, ttlMS, exp.UnixMilli(), lease); !due {
			t.Fatalf("not due %v after its grid point with the renewal not applied", after)
		}
	}
	if ttl, due := leaseTTLSpread(point, id, 0, 0, lease); !due || ttl != lease {
		t.Fatalf("no lifetime: due=%v ttl=%v, want true %v", due, ttl, lease)
	}
}

// renewDue: no cap renews every due form; a cap keeps the forms with no lifetime first, then the nearest deadlines.
func TestPickDueCapsNearestDeadlineFirst(t *testing.T) {
	var due []dueLease
	for i := 0; i < 30; i++ {
		due = append(due, dueLease{id: fmt.Sprintf("@%02d", i), expMS: int64(1000 - i*10), hasTTL: true})
	}
	due = append(due, dueLease{id: "@new", hasTTL: false, expMS: 0})
	if got := pickDue(append([]dueLease(nil), due...), 0); len(got) != 31 {
		t.Fatalf("no cap: %d renewed, want 31", len(got))
	}
	got := pickDue(append([]dueLease(nil), due...), 20)
	if len(got) != 20 || got[0].id != "@new" {
		t.Fatalf("cap 20: %d renewed, first %s, want 20 with @new first", len(got), got[0].id)
	}
	for i := 1; i < len(got); i++ {
		if i > 1 && got[i].expMS < got[i-1].expMS {
			t.Fatalf("cap 20: not nearest deadline first at %d: %v", i, got)
		}
		if got[i].expMS > 1000-11*10 {
			t.Fatalf("cap 20: %s (deadline %d) renewed before a nearer one", got[i].id, got[i].expMS)
		}
	}
}

// A form that is due in every round and never renewed takes no place under the cap, however early it sorts, or
// enough of them would hold every place for good: one older than the broker's longest ttl, and one the broker refuses
// (with no lifetime, so it sorts before all). A broker that does not answer still uses the places up: the round ends.
func TestOnlyARenewalTheBrokerGrantsTakesAPlace(t *testing.T) {
	forms := func(prefix string, ttl time.Duration, hasTTL bool) []dueLease {
		var out []dueLease
		for i := 0; i < 25; i++ {
			out = append(out, dueLease{id: fmt.Sprintf("%s%02d", prefix, i), ttl: ttl, expMS: int64(i), hasTTL: hasTTL})
		}
		return out
	}
	for _, c := range []struct {
		name    string
		first   []dueLease
		refused bool
		want    int
	}{
		{"older than the broker's longest ttl", forms("@old", BrokerMaxTTL+time.Second, true), false, 20},
		{"refused by the broker", forms("@refused", time.Hour, false), true, 20},
		{"asked, no answer", forms("@silent", time.Hour, false), false, 0},
	} {
		renewed := 0
		renewDue(append(c.first, forms("@young", BrokerMaxTTL, true)...), 20, func(d dueLease) bool {
			if strings.HasPrefix(d.id, "@young") {
				renewed++
				return false
			}
			return c.refused
		})
		if renewed != c.want {
			t.Errorf("%s: %d of the other forms renewed, want %d", c.name, renewed, c.want)
		}
	}
}

func pickDue(due []dueLease, roundCap int) []dueLease {
	var got []dueLease
	renewDue(due, roundCap, func(d dueLease) bool { got = append(got, d); return false })
	return got
}

// After a gap with no rounds (the daemon down 30 h) every child is due at once: the rounds that follow renew at most
// SpreadRoundCap each, nearest deadline first, and every child is renewed before its deadline.
func TestSpreadAfterAGapStaysUnderTheCap(t *testing.T) {
	const lease = 48 * time.Hour
	t0 := time.Date(2026, 12, 9, 13, 26, 0, 0, time.UTC)
	type child struct {
		id  string
		exp time.Time
		ttl time.Duration
	}
	kids := map[string]*child{}
	for i := 0; i < 150; i++ {
		stamp := t0.Add(-72 * time.Hour)
		c := &child{id: fmt.Sprintf("@%032x", i*7919+1), exp: t0.Add(lease)}
		c.ttl = c.exp.Sub(stamp)
		kids[c.id] = c
	}
	for h := 30; h <= 60; h++ {
		now := t0.Add(time.Duration(h) * time.Hour)
		var due []dueLease
		for _, c := range kids {
			if !now.Before(c.exp) {
				t.Fatalf("hour %d: %s lapsed", h, c.id)
			}
			if ttl, ok := leaseTTLSpread(now, c.id, c.ttl.Milliseconds(), c.exp.UnixMilli(), lease); ok {
				due = append(due, dueLease{id: c.id, ttl: ttl, expMS: c.exp.UnixMilli(), hasTTL: true})
			}
		}
		picked := pickDue(due, SpreadRoundCap)
		if len(picked) > SpreadRoundCap {
			t.Fatalf("hour %d: %d renewed, want <= %d", h, len(picked), SpreadRoundCap)
		}
		for _, d := range picked {
			c := kids[d.id]
			stamp := c.exp.Add(-c.ttl)
			c.ttl, c.exp = d.ttl, stamp.Add(d.ttl)
		}
	}
}
