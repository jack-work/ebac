package keel

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	keelcfg "github.com/jack-work/ebac/sdk/cfg/keel"
	"github.com/jack-work/ebac/sdk/model"
)

func FuzzExactNametag(f *testing.F) {
	for _, s := range [][3]string{
		{"admin ⟩ admin", "admin ⟩ admin", "admin"},
		{" admin ⟩ admin ", "admin ⟩ admin", "admin"},
		{"admin ⟩  admin", "admin ⟩  admin", " admin"},
		{"admin ⟩ admin", "admin ⟩ admin", "Admin"},
		{"admin ⟩ admin", "admin ⟩ admin\u200b", "admin"},
		{"admin ⟩ admin", "admin\u3009 admin", "admin"},
		{"admin ⟩ admin", "admin ⟩ admin ⟩ x", "admin"},
		{"ａdmin ⟩ admin", "admin ⟩ admin", "admin"},
		{"", "", ""},
		{"admin", "admin", "admin"},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, want, signed, author string) {
		e := FeedEvent{Signed: signed, Author: author}
		if exactly(e, []string{want}) {
			tw := strings.TrimSpace(want)
			if tw == "" || author == "" || signed != tw || author != nametagAccount(tw) {
				t.Fatalf("exactly matched want=%q signed=%q author=%q", want, signed, author)
			}
		}
		if keelcfg.IsNametag(want) {
			tw := strings.TrimSpace(want)
			_, account, _ := strings.Cut(tw, keelcfg.NametagSep)
			if !exactly(FeedEvent{Signed: tw, Author: account}, []string{want}) {
				t.Fatalf("IsNametag(%q) true but a keel comment signed %q by account %q never matches it", want, tw, account)
			}
		}
	})
}

func FuzzSeatNametags(f *testing.F) {
	f.Add("c9ff4e17aabbccddeeff00112233445", "admin", "jack")
	f.Add("@c9ff4e17", "admin", "")
	f.Add(" ", "a", "b")
	f.Add("x ⟩ y", "a", "b")
	f.Fuzz(func(t *testing.T, seat, a1, a2 string) {
		if !utf8.ValidString(seat) || len(seat) != len([]rune(seat)) {
			t.Skip()
		}
		out := seatNametags(seat, []string{a1, a2})
		for _, n := range out {
			if utf8.ValidString(seat) && utf8.ValidString(a1) && utf8.ValidString(a2) && !utf8.ValidString(n) {
				t.Fatalf("seatNametags(%q) made invalid UTF-8 %q", seat, n)
			}
			if !strings.Contains(n, keelcfg.NametagSep) {
				t.Fatalf("seat nametag %q has no separator", n)
			}
		}
		ref := &model.KeelRef{WaitingOn: []string{"admin ⟩ admin"}, Self: []string{"Figaro c9ff4e17 ⟩ admin"}}
		w := withSeat(ref, seat)
		if len(ref.Self) != 1 {
			t.Fatalf("withSeat grew the caller's Self: %v", ref.Self)
		}
		_ = w
	})
}

type script struct {
	b []byte
	i int
}

func (s *script) n(m int) int {
	if s.i >= len(s.b) {
		return 0
	}
	v := int(s.b[s.i]) % m
	s.i++
	return v
}

var (
	fuzzSigned  = []string{"admin ⟩ admin", "Figaro c9ff4e17 ⟩ admin", "Figaro 6e9efc9e ⟩ admin", "pat ⟩ pat", "admin", "", "admin ⟩ admin ⟩ x", "Admin ⟩ admin"}
	fuzzAccount = []string{"admin", "admin", "admin", "pat", "admin", "", "admin", "admin"}
	fuzzPaths   = []string{"doc/a.md", "doc/b.md", "x/c.md", "2026/12/06/n.md"}
	fuzzGlobs   = [][]string{nil, {"doc/**"}, {"*/a.md"}, {"*/*/*/*.md"}, {"doc/a.md", "x/**"}}
)

func fuzzRef(s *script) *model.KeelRef {
	return &model.KeelRef{Repo: "jack/notes", Paths: fuzzGlobs[s.n(len(fuzzGlobs))],
		WaitingOn: []string{"admin ⟩ admin"}, Self: []string{"Figaro c9ff4e17 ⟩ admin"}}
}

func fuzzWorld(s *script, base map[string][]Thread, bump int) map[string][]Thread {
	out := map[string][]Thread{}
	nt := 1 + s.n(4)
	for t := 0; t < nt; t++ {
		p := fuzzPaths[s.n(len(fuzzPaths))]
		th := Thread{ID: fmt.Sprintf("t%d", t), Resolved: s.n(3) == 0}
		nc := 1 + s.n(3)
		for c := 0; c < nc; c++ {
			k := s.n(len(fuzzSigned))
			body := fmt.Sprintf("body %d", s.n(3))
			if s.n(4) == 0 {
				body += fmt.Sprintf(" edit %d", bump)
			}
			th.Comments = append(th.Comments, Comment{ID: fmt.Sprintf("t%dc%d", t, c), Author: fuzzSigned[k], Account: fuzzAccount[k], Body: body})
		}
		out[p] = append(out[p], th)
	}
	return out
}

func FuzzKeelDiffInvariants(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{4, 7, 1, 2, 3, 3, 3, 0, 1, 0, 2, 0, 1, 2, 3, 9, 8, 7, 6, 5, 4, 3, 2, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		s := &script{b: data}
		ref := fuzzRef(s)
		w1 := fuzzWorld(s, nil, 0)
		st := &model.KeelState{}
		ev, items, index := keelDiff(st, ref, w1)
		if len(ev) != 0 || len(items) != 0 {
			t.Fatalf("first round announced %d events", len(ev))
		}
		for id, ix := range index {
			if !model.KeelPathMatches(ix.Path, ref.Paths) {
				t.Fatalf("index %s on %s outside paths %v", id, ix.Path, ref.Paths)
			}
		}
		ev, _, _ = keelDiff(st, ref, w1)
		if len(ev) != 0 {
			t.Fatalf("replaying the same fetch announced %d events: %+v", len(ev), ev)
		}
		w2 := fuzzWorld(s, w1, 1)
		before := map[string]string{}
		for k, v := range st.Seen {
			before[k] = v
		}
		ev, items, _ = keelDiff(st, ref, w2)
		byID := map[string]Comment{}
		resolved := map[string]bool{}
		for p, ts := range w2 {
			for _, th := range ts {
				resolved[th.ID] = th.Resolved
				for _, c := range th.Comments {
					byID[c.ID] = c
				}
				_ = p
			}
		}
		for _, e := range ev {
			if !model.KeelPathMatches(e.Path, ref.Paths) {
				t.Fatalf("event on %s outside paths %v", e.Path, ref.Paths)
			}
			if e.Comment == "" {
				continue
			}
			c := byID[e.Comment]
			who := FeedEvent{Signed: c.Author, Author: c.Account}
			if exactly(who, ref.Self) {
				t.Fatalf("the seat's own comment %s was announced", e.Comment)
			}
			if e.Tier == model.TierWake {
				if !shouldWake(who, ref) {
					t.Fatalf("wake for %q/%q who is neither waited-on nor a stranger", c.Author, c.Account)
				}
				_, had := before[e.Comment]
				if had && resolved[e.ThreadID] {
					t.Fatalf("an edit in a resolved thread woke the seat: %+v", e)
				}
			}
			if _, ok := items["keel-"+e.Comment]; !ok {
				t.Fatalf("event %s has no inbox item", e.Comment)
			}
		}
		if len(items) > len(ev) {
			t.Fatalf("%d items for %d events", len(items), len(ev))
		}
	})
}

func FuzzPollAndFeedAgreeOnTheWake(f *testing.F) {
	f.Add(byte(0), byte(0), byte(0), byte(0))
	f.Add(byte(1), byte(2), byte(1), byte(1))
	f.Add(byte(3), byte(0), byte(1), byte(0))
	f.Add(byte(5), byte(5), byte(0), byte(1))
	f.Fuzz(func(t *testing.T, who, glob, resolved, edit byte) {
		k := int(who) % len(fuzzSigned)
		ref := &model.KeelRef{Repo: "jack/notes", Paths: fuzzGlobs[int(glob)%len(fuzzGlobs)],
			WaitingOn: []string{"admin ⟩ admin"}, Self: []string{"Figaro c9ff4e17 ⟩ admin"}}
		isEdit := edit%2 == 1
		th := func(body string, with bool) map[string][]Thread {
			cs := []Comment{{ID: "c0", Author: "pat ⟩ pat", Account: "pat", Body: "first"}}
			if with {
				cs = append(cs, Comment{ID: "c1", Author: fuzzSigned[k], Account: fuzzAccount[k], Body: body})
			}
			return map[string][]Thread{"doc/a.md": {{ID: "t1", Resolved: resolved%2 == 1, Comments: cs}}}
		}
		st := &model.KeelState{}
		var feedKind string
		if isEdit {
			keelDiff(st, ref, th("old", true))
			feedKind = "comment.edited"
		} else {
			keelDiff(st, ref, th("", false))
			feedKind = "comment.created"
		}
		poll, _, _ := keelDiff(st, ref, th("new", true))
		fe := FeedEvent{Seq: 1, Kind: feedKind, Thread: "t1", Comment: "c1", Author: fuzzAccount[k], Signed: fuzzSigned[k], Path: "doc/a.md"}
		feed := feedDiff(0, ref, []FeedEvent{fe}, th("new", true))
		if len(poll) != len(feed.events) {
			t.Fatalf("poll %d events, feed %d (who %q resolved %v edit %v)", len(poll), len(feed.events), fuzzSigned[k], resolved%2 == 1, isEdit)
		}
		for i := range poll {
			if poll[i].Tier != feed.events[i].Tier || poll[i].Kind != feed.events[i].Kind {
				t.Fatalf("poll %+v vs feed %+v", poll[i], feed.events[i])
			}
		}
	})
}

func FuzzFeedDiffOrdering(f *testing.F) {
	f.Add(int64(0), []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Add(int64(3), []byte{9, 9, 9, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4})
	f.Add(int64(-5), []byte{0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, after int64, data []byte) {
		s := &script{b: data}
		ref := fuzzRef(s)
		world := fuzzWorld(s, nil, 0)
		var comments []string
		pathOf := map[string]string{}
		for p, ts := range world {
			for _, th := range ts {
				for _, c := range th.Comments {
					comments = append(comments, c.ID)
					pathOf[c.ID] = p
				}
			}
		}
		sort.Strings(comments)
		kinds := []string{"comment.created", "comment.edited", "thread.resolved", "thread.reopened", "comment.deleted"}
		var evs []FeedEvent
		for n := s.n(10); n > 0; n-- {
			c := "gone"
			if s.n(5) != 0 && len(comments) > 0 {
				c = comments[s.n(len(comments))]
			}
			k := s.n(len(fuzzSigned))
			p := fuzzPaths[s.n(len(fuzzPaths))]
			if q, ok := pathOf[c]; ok {
				p = q
			}
			evs = append(evs, FeedEvent{Seq: int64(s.n(12)), Kind: kinds[s.n(len(kinds))], Thread: "t0", Comment: c,
				Author: fuzzAccount[k], Signed: fuzzSigned[k], Path: p})
		}
		r := feedDiff(after, ref, evs, world)
		seenComment := map[string]int{}
		for _, e := range r.events {
			if e.Comment != "" {
				seenComment[e.Comment]++
				if seenComment[e.Comment] > 1 {
					t.Fatalf("comment %s announced twice in one batch", e.Comment)
				}
			}
			if !model.KeelPathMatches(e.Path, ref.Paths) {
				t.Fatalf("event outside paths: %+v", e)
			}
		}
		want := 0
		for _, e := range evs {
			if e.Seq > after && model.KeelPathMatches(e.Path, ref.Paths) && (e.Kind == "thread.resolved" || e.Kind == "thread.reopened") {
				want++
			}
		}
		got := 0
		for _, e := range r.events {
			if e.Kind == EvKeelResolved || e.Kind == EvKeelReopened {
				got++
			}
		}
		if got != want {
			t.Fatalf("resolve/reopen events: got %d want %d", got, want)
		}
	})
}
