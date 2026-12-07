package form

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jack-work/figaro/api/rpc"

	"github.com/jack-work/ebac/internal/figaro"
	"github.com/jack-work/ebac/sdk/model"
)

// Census is ONE listing of figaro and the ebac forms read from it (#102):
// everything a roster needs (critics, broken critics, their snapshots, the
// ebacd heartbeat, role forms' holders) comes from one list and at most one
// read per form. It used to be two lists plus a read of every ebac form per
// listing, a third list plus a read of every form in figaro for the
// heartbeat, and one more read per critic for its snapshot.
type Census struct {
	// Rows is the global list as figaro answered it.
	Rows []rpc.FigaroInfoResponse
	// Forms are the ebac forms read, in list order: critic forms and every
	// other ebac form that is not a critic's child (the heartbeat, the
	// roster, the queue). A critic's child form is never read.
	Forms []*CriticForm
}

// ErrCensusOverCap: a census would read more forms than Store.CensusReadCap.
var ErrCensusOverCap = errors.New("census over its read cap")

// Census lists figaro once and reads the ebac forms worth reading. A
// critic's child forms (ebac-<critic>-<key>, the github cache's entities:
// hundreds) are skipped without a read: the forms are read shortest name
// first, and a form a critic already read names in its runtime.children
// (and whose name extends that critic's form name) is never read. A form whose name extends another candidate's waits until that
// candidate is read, so a child is only read when no live critic claims it.
func (s *Store) Census(ctx context.Context) (*Census, error) {
	ang, err := s.Fig.Angelus()
	if err != nil {
		return nil, err
	}
	resp, err := figaro.AuditAng(rpc.MethodList, "", ang).ListGlobal(ctx)
	if err != nil {
		return nil, fmt.Errorf("list forms: %w", err)
	}
	c := &Census{Rows: resp.Figaros}
	cands := candidateRows(resp.Figaros)
	read := make([]*CriticForm, len(cands))
	done := make([]bool, len(cands))
	claimed := map[string]string{} // child id -> the name the core gave it (ebac-<critic>-<key>)
	critics := map[string]bool{}   // names of the critics read so far
	orphans := map[string]bool{}   // names proven to be a live critic's unlisted children (#156b)
	childShaped := extendsACandidate(cands)
	reads := 0
	for {
		var ready []int
		first := map[string]int{} // the first unread form of each name: its twins wait for it
		for i, r := range cands {
			if done[i] {
				continue
			}
			if isClaimed(r, claimed) || orphans[r.Name] {
				done[i] = true // a live critic's child: never read
				continue
			}
			if _, seen := first[r.Name]; !seen {
				first[r.Name] = i
			}
		}
		for i := range cands {
			if done[i] || (childShaped[i] && first[cands[i].Name] != i) || waitsOnParent(i, cands, done, claimed) {
				continue
			}
			ready = append(ready, i)
		}
		if len(ready) == 0 {
			break
		}
		if s.CensusReadCap > 0 && reads+len(ready) > s.CensusReadCap {
			return nil, fmt.Errorf("%w: %d read, %d more ready, cap %d (of %d ebac form rows): refused before reading them",
				ErrCensusOverCap, reads, len(ready), s.CensusReadCap, len(cands))
		}
		reads += len(ready)
		forms, err := s.readAll(ctx, cands, ready)
		if err != nil {
			return nil, err
		}
		for k, i := range ready {
			done[i] = true
			read[i] = forms[k]
			if f := forms[k]; f != nil {
				if w, err := f.Critic(); err == nil {
					critics[w.Name] = true
					for key, id := range f.ebac().Runtime.Children {
						claimed[bareID(id)] = "ebac-" + w.Name + "-" + key
					}
				}
				if p := orphanOf(f, cands[i].Name, critics); p != "" {
					orphans[cands[i].Name] = true // its twins (same name) are the same critic's children: not read
				}
			}
		}
	}
	for _, f := range read {
		if f != nil {
			c.Forms = append(c.Forms, f)
		}
	}
	return c, nil
}

// isClaimed: a read critic names r in its runtime.children under key, AND
// r carries exactly the name the core gives that child (ebac-<critic>-<key>,
// poll.childName). A claim on any other form is ignored, so a mistaken
// children entry cannot hide another critic's form.
func isClaimed(r rpc.FigaroInfoResponse, claimed map[string]string) bool {
	name, ok := claimed[bareID(r.ID)]
	return ok && r.Name == name
}

// waitsOnParent: candidate i's name extends (name + "-") another candidate
// not yet read and not claimed, which may be the critic whose child it is.
func waitsOnParent(i int, cands []rpc.FigaroInfoResponse, done []bool, claimed map[string]string) bool {
	for j, p := range cands {
		if j == i || done[j] || isClaimed(p, claimed) {
			continue
		}
		if strings.HasPrefix(cands[i].Name, p.Name+"-") {
			return true
		}
	}
	return false
}

// A critic's orphan children repeat one name (a critic that cannot record
// its children re-mints them every round: ~9.6k forms over ~93 names seen
// 12-04). Census reads the first form of a name; when it proves to be
// a read critic's child (orphanOf), its twins are never read (#156b). A
// critic name is unique, so twins are never two live critics.

// extendsACandidate marks the candidates whose name extends another
// candidate's (name + "-"): only those can be a critic's children, so only
// their same-name twins wait for the first one (other twins, like two forms
// named ebac-queue, are read in one batch as before).
func extendsACandidate(cands []rpc.FigaroInfoResponse) []bool {
	names := make(map[string]bool, len(cands))
	for _, r := range cands {
		names[r.Name] = true
	}
	out := make([]bool, len(cands))
	for i, r := range cands {
		for k := strings.IndexByte(r.Name, '-'); k >= 0; {
			if names[r.Name[:k]] {
				out[i] = true
				break
			}
			n := strings.IndexByte(r.Name[k+1:], '-')
			if n < 0 {
				break
			}
			k += 1 + n
		}
	}
	return out
}

// orphanOf is the critic whose child f is when f is a core-minted child
// (kind ebac.child) of a critic already read, carrying the name the core
// gives that critic's children (ebac-<critic>-<key>); else "".
func orphanOf(f *CriticForm, name string, critics map[string]bool) string {
	if f.Kind() != childKindName {
		return ""
	}
	var p string
	if json.Unmarshal(f.Keys["parent_critic"], &p) != nil || p == "" || !critics[p] {
		return ""
	}
	if !strings.HasPrefix(name, "ebac-"+p+"-") {
		return ""
	}
	return p
}

// childKindName is the kind the core writes on a critic's child form
// (internal/poll childKind).
const childKindName = "ebac.child"

// readAll reads cands[idx] with at most ReadConcurrency in flight (#100); a
// form gone between the list and the read is nil.
func (s *Store) readAll(ctx context.Context, cands []rpc.FigaroInfoResponse, idx []int) ([]*CriticForm, error) {
	forms := make([]*CriticForm, len(idx))
	errs := make([]error, len(idx))
	sem := make(chan struct{}, ReadConcurrency)
	var wg sync.WaitGroup
	for k, i := range idx {
		wg.Add(1)
		sem <- struct{}{}
		go func(k int, id string) {
			defer wg.Done()
			defer func() { <-sem }()
			forms[k], errs[k] = s.ReadForm(ctx, id)
		}(k, cands[i].ID)
	}
	wg.Wait()
	for k := range idx {
		if errors.Is(errs[k], figaro.ErrFormGone) {
			forms[k] = nil
			continue
		}
		if errs[k] != nil {
			return nil, errs[k]
		}
	}
	return forms, nil
}

// candidateRows picks the list rows worth reading as ebac forms, from the row
// alone. Archived forms are never read: a read renews their keepalive.
func candidateRows(rows []rpc.FigaroInfoResponse) []rpc.FigaroInfoResponse {
	var out []rpc.FigaroInfoResponse
	for _, r := range rows {
		if r.Kind != "form" || !strings.HasPrefix(r.Name, "ebac-") || strings.HasPrefix(r.Name, model.ArchivedFormPrefix) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func bareID(id string) string { return strings.TrimPrefix(id, "@") }

// Critics are the census forms declaring kind ebac.critic, in list order.
func (c *Census) Critics() []*CriticForm {
	var out []*CriticForm
	for _, f := range c.Forms {
		if f.Kind() == criticKind {
			out = append(out, f)
		}
	}
	return out
}

// OfKind are the census forms declaring kind k.
func (c *Census) OfKind(k string) []*CriticForm {
	var out []*CriticForm
	for _, f := range c.Forms {
		if f.Kind() == k {
			out = append(out, f)
		}
	}
	return out
}

// Form is the census's read of form id, nil when it was not read.
func (c *Census) Form(id string) *CriticForm {
	for _, f := range c.Forms {
		if bareID(f.ID) == bareID(id) {
			return f
		}
	}
	return nil
}

// Row is the list row of id, ok false when figaro did not list it.
func (c *Census) Row(id string) (rpc.FigaroInfoResponse, bool) {
	for _, r := range c.Rows {
		if bareID(r.ID) == bareID(id) {
			return r, true
		}
	}
	return rpc.FigaroInfoResponse{}, false
}

// Kind is the form's kind key ("" when absent).
func (f *CriticForm) Kind() string {
	var k string
	_ = json.Unmarshal(f.Keys["kind"], &k)
	return k
}

// CriticsOf are the census's usable critics by name (sorted); a form whose
// critic key is unusable is BrokenOf's, a second form claiming a name is
// reported and skipped.
func (s *Store) CriticsOf(c *Census) []*model.Critic {
	var out []*model.Critic
	seen := map[string]string{}
	for _, f := range c.Critics() {
		w, err := f.Critic()
		if err != nil {
			fmt.Fprintf(os.Stderr, "ebac: unreadable critic form %s: %v\n", f.ID, err)
			continue
		}
		if other, dup := seen[w.Name]; dup {
			fmt.Fprintf(os.Stderr, "ebac: critic %s claimed by %s and %s\n", w.Name, other, f.ID)
			continue
		}
		seen[w.Name] = f.ID
		s.setForm(w.Name, f.ID)
		s.remember(f.ID, f.Keys["critic"])
		if r, refused := s.StateRefused(f.ID); refused {
			w.StateRefused = "since " + r.At.UTC().Format(time.RFC3339) + ": " + model.FirstLine(r.Error)
		}
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// BrokenOf are the census's critic forms whose critic key is unusable.
func BrokenOf(c *Census) []Broken {
	var out []Broken
	for _, f := range c.Critics() {
		if _, err := f.Critic(); err != nil {
			b := Broken{FormID: f.ID, Err: err.Error()}
			_ = json.Unmarshal(f.Keys["name"], &b.FormName)
			_ = json.Unmarshal(f.Keys["target-aria"], &b.Holder)
			_ = json.Unmarshal(f.Keys[model.CriticErrorKey], &b.Noted)
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FormName < out[j].FormName })
	return out
}
