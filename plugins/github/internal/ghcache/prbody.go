package ghcache

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jack-work/ebac/sdk/model"
	"github.com/jack-work/ebac/sdk/prbody"
)

// The PR body renderer. A pull request whose repo has a trusted body schema
// (model.GHWrite.PRBodySchemas) and that is ENROLLED has its body rendered
// from its entity form's body key (the schema's slots, sdk/prbody):
//   - enrolled: the form's prbody.enrolled when a seat set it, else the body
//     on GitHub carries the stamp or the enroll line. Unenrolled: its body is
//     never read into the form, rendered or written.
//   - on enrolling, the body on GitHub is parsed into the form (strict, else
//     loose; an ambiguous slot is left empty with an alarm) unless the form
//     already carries body (a create, or a seat who filled it first).
//   - a seat's edit of body waits PBSettle for the next edit (one render per
//     burst, a timed wake asks for it), then is rendered with the PR's
//     changed paths and author, and written in ONE edit, only while GitHub's
//     body is still the one last agreed (an edit made on GitHub meanwhile is
//     a conflict alarm, never overwritten). A refusal names each slot.
//   - an edit made on GitHub while the form is at its base is read back into
//     the form (GitHub's stands).
//   - generator-only slots (evidence) refuse a seat's write: it is reverted.
//   - a body taken in from outside (read into the form, or a foreign body a
//     seat filled the form from) may carry facts no slot holds: each line
//     whose fact tokens the render drops is named in an unmapped alarm and
//     nothing renders until a slot holds them or a seat acks (#92s, #92s2).
//   - more than PBLoopMax writes of one PR in an hour is a render loop: an
//     alarm, and no write until a seat acks it.

// PBSettle is how long a seat's body edit must rest before it is rendered.
const PBSettle = 30 * time.Second

// PBLoopMax is the body writes of one PR an hour past which the renderer
// stops (a render loop).
const PBLoopMax = 6

// PB alarm kinds and fields.
const (
	AlarmRenderLoop = "render-loop"
	AlarmAmbiguous  = "ambiguous"
	AlarmUnmapped   = "unmapped"
	pbField         = "prbody"
)

// PBState is one enrolled PR's renderer bookkeeping.
type PBState struct {
	// Base is the body slots last agreed: rendered and written, or read from
	// the body on GitHub. The form at its base asks for nothing.
	Base json.RawMessage `json:"base,omitempty"`
	// Body is the hash of the body on GitHub as last agreed (written by the
	// renderer, or read): another value there is an edit made on GitHub.
	Body string `json:"body,omitempty"`
	// Seen and SeenAt are the form's slots as first seen moved, and when: a
	// render waits until they rest PBSettle.
	Seen   string    `json:"seen,omitempty"`
	SeenAt time.Time `json:"seen_at,omitzero"`
	// Edits are this PR's body writes in the last hour; Loop is set by the
	// render-loop alarm (cleared by its ack).
	Edits []time.Time `json:"edits,omitempty"`
	Loop  bool        `json:"loop,omitempty"`
	// Pull and PullBody are a read of GitHub's body into the form not yet
	// seen landed: the base moves to them only once the form shows them.
	Pull     json.RawMessage `json:"pull,omitempty"`
	PullBody string          `json:"pull_body,omitempty"`
	// Ours: the body agreed carries the renderer's stamp (its own write, or
	// a stamped body read): a body on GitHub without it was unstamped.
	Ours bool `json:"ours,omitempty"`
	// Style is the StyleEpoch the body agreed was rendered at (0: plain). A
	// PR the schema's style names, agreed below StyleEpoch, is rendered once
	// more with no seat edit (#92g): its first readable body.
	Style int `json:"style,omitempty"`
	// Intake are the prose lines of a body taken in from outside (#92s: read
	// into the form, or a body a seat first filled the form from). A render
	// writes only when its body carries each one's facts (prbody.Unmapped);
	// cleared when a render lands or a seat acks the unmapped alarm. A read
	// into the form is narrowed once to the lines its own values' render
	// does not carry (the rest are the seat's to edit). LostAt is the form
	// (hash) last refused: the same form is not read from GitHub again.
	Intake   []string `json:"intake,omitempty"`
	LostAt   string   `json:"lost_at,omitempty"`
	Narrowed bool     `json:"narrowed,omitempty"`
}

// proofOf is the evidence generator's value for the schema's proof slot
// (the merge rules' ProofSlot, else proof_of_build, when that slot is the
// generator's): each merge pipeline that finished at the head, as
// "<pipeline>: ADO run <id> at <head 12>, <pass|fail>", joined by "; ".
// "" (keep what the slot holds) when the repo has no merge rules, the slot
// is a seat's, or no pipeline has finished with a run id.
func proofOf(sc *prbody.Schema, g GH) (key, val string) {
	rules := mergeRules(sc)
	if rules == nil {
		return "", ""
	}
	key = rules.ProofSlot
	if key == "" {
		key = "proof_of_build"
	}
	if sc.Slots[key].Writer != prbody.WriterGenerator || g.Head == "" {
		return key, ""
	}
	head := g.Head
	if len(head) > 12 {
		head = head[:12]
	}
	var out []string
	for _, name := range rules.Pipelines {
		c := g.Checks[name]
		if c == nil || c.RunID == 0 || c.State != "pass" && c.State != "fail" {
			continue
		}
		out = append(out, fmt.Sprintf("%s: ADO run %d at %s, %s", name, c.RunID, head, c.State))
	}
	return key, strings.Join(out, "; ")
}

// pbAcked is a seat's ack of a renderer alarm: the unmapped one drops the
// lines no slot holds (the next render writes the body without them).
func pbAcked(e *Entity, key string) {
	if key == AlarmUnmapped+"."+pbField && e.PB != nil {
		e.PB.Intake, e.PB.LostAt = nil, ""
	}
}

// MaxLostNamed bounds the lines an unmapped alarm names (the rest counted).
const MaxLostNamed = 5

// lose raises the unmapped alarm naming the lines a render would drop.
func (s *syncer) lose(k string, e *Entity, lost []string) {
	key := AlarmUnmapped + "." + pbField
	named := lost
	if len(named) > MaxLostNamed {
		named = named[:MaxLostNamed]
	}
	q := make([]string, len(named))
	for i, l := range named {
		q[i] = fmt.Sprintf("%q", cut(l, 50))
	}
	more := ""
	if n := len(lost) - len(named); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	delete(e.Alarms, key) // the detail names the lines still lost now
	s.alarm(k, e, AlarmUnmapped, pbField, fmt.Sprintf("%d line(s) of the body no slot holds, not rendered until a slot holds each (or ack to drop them): %s%s",
		len(lost), strings.Join(q, ", "), more), nil, nil, nil)
}

// StyleEpoch is the readable render's version (sdk/prbody style.go): raising
// it renders every styled PR once more.
const StyleEpoch = 1

func pbAlarmField(key string) string { return pbField + "-" + key }

// schemaFor is repo's body schema, loaded once a round (nil: none, or it
// does not load: logged).
func (s *syncer) schemaFor(repo string) *prbody.Schema {
	if s.schemas == nil {
		s.schemas = map[string]*prbody.Schema{}
	}
	if sc, ok := s.schemas[repo]; ok {
		return sc
	}
	var sc *prbody.Schema
	if raw, ok := s.p.Schemas[repo]; ok {
		var err error
		if sc, err = prbody.Load(raw); err != nil {
			s.logf("prbody: the %s schema does not load: %v (no body is rendered)", repo, err)
			sc = nil
		}
	}
	s.schemas[repo] = sc
	return sc
}

// enrolled says whether the PR's body is the renderer's, and whether it was
// just unenrolled by removing the stamp on GitHub (the form's
// prbody.enrolled is then set false, so it stays unenrolled).
func enrolled(fv *formView, e *Entity, body string, sc *prbody.Schema) (in, unstamped bool) {
	stamped := prbody.Parse(sc, body).Enroll
	if fv != nil && fv.enrolled != nil {
		if !*fv.enrolled {
			return false, false
		}
		if e.PB != nil && e.PB.Ours && !stamped && hash12(body) != e.PB.Body {
			return false, true // the stamp the renderer wrote was removed on GitHub
		}
		return true, false
	}
	return stamped, false
}

func pbValues(raw json.RawMessage) (prbody.Values, error) {
	v := prbody.Values{}
	if len(raw) == 0 || string(raw) == "null" {
		return v, nil
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

// pbHash is a stable hash of slot values (JSON: map keys sorted).
func pbHash(v prbody.Values) string { return hash12(string(mustJSON(v))) }

// pbPending says whether an enrolled entity's form asks for a body write
// (Run's 4b: such a form is read deep this round). It asks for none prbody()
// will not render: an ENDED entity (its write path is shed, #71s; #162: a
// closed PR enrolled by its form with no PB state was read deep every round)
// or a repo with no schema.
func pbPending(fv *formView, e *Entity, schemas map[string]json.RawMessage) bool {
	if fv == nil || e.Kind == KindIssue || e.ended() || !e.EndedAt.IsZero() {
		return false
	}
	if _, ok := schemas[e.Repo]; !ok {
		return false
	}
	if e.PB == nil {
		return fv.enrolled != nil && *fv.enrolled
	}
	if fv.enrolled != nil && !*fv.enrolled {
		return true
	}
	if len(fv.bodyRaw) == 0 {
		return false
	}
	f, err := pbValues(fv.bodyRaw)
	if err != nil {
		return true
	}
	b, _ := pbValues(e.PB.Base)
	return pbHash(f) != pbHash(b)
}

// prFresh is a PR as read right before a body write.
type prFresh struct {
	ID     string
	Body   string
	Author string
	Paths  []string
	More   bool // more changed files than read: the conditions are unknown
}

// MaxPRFiles bounds the changed paths read for a render.
const MaxPRFiles = 100

func prFreshQuery(repo string, n int) string {
	owner, name := splitRepo(repo)
	return fmt.Sprintf(`{ r: repository(owner:%q,name:%q){ pullRequest(number:%d){ id body author{ login } files(first:%d){ totalCount nodes{ path } } } } }`,
		owner, name, n, MaxPRFiles)
}

func (s *syncer) readPR(repo string, n int) (*prFresh, error) {
	data, errs, err := s.gh.GraphQLPartial(s.ctx, prFreshQuery(repo, n))
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s %s", errs[0].Type, errs[0].Message)
	}
	var ans struct {
		R *struct {
			PR *struct {
				ID     string `json:"id"`
				Body   string `json:"body"`
				Author *Login `json:"author"`
				Files  struct {
					TotalCount int `json:"totalCount"`
					Nodes      []struct {
						Path string `json:"path"`
					} `json:"nodes"`
				} `json:"files"`
			} `json:"pullRequest"`
		} `json:"r"`
	}
	if err := json.Unmarshal(data, &ans); err != nil {
		return nil, err
	}
	if ans.R == nil || ans.R.PR == nil {
		return nil, fmt.Errorf("%s#%d is not on GitHub", repo, n)
	}
	p := ans.R.PR
	f := &prFresh{ID: p.ID, Body: p.Body, More: p.Files.TotalCount > len(p.Files.Nodes)}
	if p.Author != nil {
		f.Author = p.Author.Login
	}
	for _, x := range p.Files.Nodes {
		f.Paths = append(f.Paths, x.Path)
	}
	return f, nil
}

const updatePRBodyMutation = `mutation($p:ID!,$b:String!){ updatePullRequest(input:{pullRequestId:$p,body:$b}){ pullRequest{ body } } }`

// clearPB drops the renderer's alarms of e (all, or all but keep).
func clearPB(e *Entity, keep ...string) {
	for key := range e.Alarms {
		_, field, _ := strings.Cut(key, ".")
		if field == pbField || strings.HasPrefix(field, pbField+"-") {
			if !slices.Contains(keep, key) {
				delete(e.Alarms, key)
			}
		}
	}
}

// pbSets are the renderer's form keys to set this round (nil: unchanged).
type pbSets struct {
	body, prbody json.RawMessage
}

// prbody runs the renderer for one PR entity read this round (pr: the deep
// read). It returns the form keys to set, and asks for a timed wake while an
// edit settles.
func (s *syncer) prbody(k string, e *Entity, pr *PR, g GH, fv *formView) pbSets {
	if e.Kind == KindIssue || pr == nil || pr.State == "MERGED" || pr.State == "CLOSED" {
		return pbSets{} // an ended PR's body is never rendered: its write path is shed (#162)
	}
	sc := s.schemaFor(e.Repo)
	if sc == nil {
		return pbSets{}
	}
	in, unstamped := enrolled(fv, e, pr.Body, sc)
	if !in {
		if e.PB != nil {
			e.PB = nil
			clearPB(e)
			s.logf("%s: unenrolled: its body is no longer the renderer's", k)
		}
		if unstamped {
			return pbSets{prbody: mustJSON(map[string]bool{"enrolled": false})}
		}
		return pbSets{}
	}
	return pbSets{body: s.render(k, e, pr, g, fv, sc)}
}

// render is prbody's work on an enrolled PR: the body key to set (nil: none).
func (s *syncer) render(k string, e *Entity, pr *PR, g GH, fv *formView, sc *prbody.Schema) json.RawMessage {
	ghHash := hash12(pr.Body)
	var formRaw json.RawMessage
	if fv != nil {
		formRaw = fv.bodyRaw
	}
	if e.PB == nil {
		e.PB = &PBState{}
		if len(formRaw) == 0 {
			return s.pbPull(k, e, sc, pr.Body, ghHash, "enrolled: the body on GitHub read into the form")
		}
		// The form already holds slots (a create, or a seat first): they render.
		e.PB.Body = ghHash
		e.PB.Intake = prbody.ProseLines(pr.Body) // a create's own render is carried whole: it costs nothing
	}
	F, err := pbValues(formRaw)
	if err != nil {
		s.alarm(k, e, AlarmUnparseable, pbField, "body on the form is not a map of slots ("+err.Error()+"): not rendered", nil, string(formRaw), nil)
		return nil
	}
	delete(e.Alarms, AlarmUnparseable+"."+pbField)
	if e.PB.Pull != nil {
		// A read into the form moves the base once the form shows it (landed);
		// one that did not land is dropped (read again below if still due).
		if P, _ := pbValues(e.PB.Pull); len(formRaw) > 0 && pbHash(F) == pbHash(P) {
			e.PB.Base, e.PB.Body = e.PB.Pull, e.PB.PullBody
			e.PB.Ours = prbody.Parse(sc, pr.Body).Enroll && hash12(pr.Body) == e.PB.PullBody
		}
		e.PB.Pull, e.PB.PullBody = nil, ""
	}
	// The evidence generator's proof of build (#92s): the merge pipelines that
	// finished at the head. Applied after a pull has landed (the form as read).
	// A new value renders once (it settles like an edit);
	// the form is set to it with the render.
	hSeat := pbHash(F) // the form as the seat left it: an edit on GitHub is judged against it
	genKey, genVal := proofOf(sc, g)
	seatProof := F[genKey]
	if genVal != "" {
		F[genKey] = genVal
	}
	B, _ := pbValues(e.PB.Base)
	hF, hB := pbHash(F), pbHash(B)
	genSet := genVal != "" && string(mustJSON(seatProof)) != string(mustJSON(genVal))
	if ghHash != e.PB.Body {
		if hSeat == hB && len(e.PB.Base) > 0 || len(e.PB.Base) == 0 && len(formRaw) == 0 {
			return s.pbPull(k, e, sc, pr.Body, ghHash, "the body was edited on GitHub: read into the form")
		}
		s.alarm(k, e, AlarmConflict, pbField, "the body was edited on GitHub and its slots on the form since the last render: GitHub's stands until the form is set back (or the body edit is reverted on GitHub)", nil, nil, nil)
		return nil
	}
	// A body stamped with another form (a create's first stamp) is stamped
	// again with this one: a render, with no settle (no seat is editing).
	restamp := false
	if fid := s.children[k]; fid != "" && hF == hB && len(e.PB.Base) > 0 {
		if st := prbody.Parse(sc, pr.Body); st.FormToken != "" && st.FormToken != prbody.StampToken(fid) {
			restamp = true
		}
	}
	// A PR the style names, agreed in another layout: rendered once, no settle.
	// Only a body read back strictly (every slot whole) is restyled: a loose read
	// may have lost parts, and a restyle writes with no seat edit (#92g review 1).
	restyle := hF == hB && len(e.PB.Base) > 0 && sc.Styled(e.N) && e.PB.Style != StyleEpoch && prbody.Parse(sc, pr.Body).Strict
	restamp = restamp || restyle
	if hF == hB && len(e.PB.Base) > 0 && !restamp {
		e.PB.Seen, e.PB.SeenAt = "", time.Time{}
		return nil
	}
	now := s.now
	if !restamp {
		if e.PB.Seen != hF {
			e.PB.Seen, e.PB.SeenAt = hF, now
			s.rewake(k, now.Add(PBSettle))
			return nil
		}
		if at := e.PB.SeenAt.Add(PBSettle); now.Before(at) {
			s.rewake(k, at)
			return nil
		}
	}
	var edits []time.Time
	for _, t := range e.PB.Edits {
		if now.Sub(t) < time.Hour {
			edits = append(edits, t)
		}
	}
	e.PB.Edits = edits
	if e.PB.Loop {
		if _, up := e.Alarms[AlarmRenderLoop+"."+pbField]; up {
			return nil // stopped until a seat acks it
		}
		e.PB.Loop = false
	}
	if len(edits) >= PBLoopMax {
		e.PB.Loop = true
		s.alarm(k, e, AlarmRenderLoop, pbField, fmt.Sprintf("%d body writes in the last hour: a render loop? nothing is rendered until this alarm is acked", len(edits)), nil, nil, nil)
		return nil
	}
	// Evidence slots are the generator's: a seat's write is set back.
	var set json.RawMessage
	reverted := false
	var evidence []string // the evidence alarms this round raised: a render after them keeps them
	for _, key := range sortedKeys(sc.Slots) {
		if sc.Slots[key].Writer != prbody.WriterGenerator {
			continue
		}
		if key == genKey && genVal != "" {
			// generated this round: a seat's own value (neither the base nor
			// the generator's) is still a refused write, named
			if sv := string(mustJSON(seatProof)); sv != string(mustJSON(B[key])) && sv != string(mustJSON(genVal)) {
				evidence = append(evidence, AlarmWriteRefused+"."+pbAlarmField(key))
				s.alarm(k, e, AlarmWriteRefused, pbAlarmField(key), "written by the evidence generator only: a seat's value is set back", nil, nil, nil)
			}
			continue
		}
		if string(mustJSON(F[key])) == string(mustJSON(B[key])) {
			continue
		}
		if b, ok := B[key]; ok {
			F[key] = b
		} else {
			delete(F, key)
		}
		reverted = true
		evidence = append(evidence, AlarmWriteRefused+"."+pbAlarmField(key))
		s.alarm(k, e, AlarmWriteRefused, pbAlarmField(key), "written by the evidence generator only: a seat's value is set back", nil, nil, nil)
	}
	// The form is set to the generated proof only with a render that lands
	// (#92s review B1); a deferred or refused render sets back a seat's
	// evidence write only.
	if reverted || genSet {
		set = mustJSON(F)
	}
	var deferred json.RawMessage
	if reverted {
		D := maps.Clone(F)
		if genVal != "" {
			if b, ok := B[genKey]; ok {
				D[genKey] = b
			} else {
				delete(D, genKey)
			}
		}
		deferred = mustJSON(D)
	}
	// The same form already refused for prose it drops: not read again.
	if len(e.PB.Intake) > 0 && e.PB.LostAt == hF {
		if _, up := e.Alarms[AlarmUnmapped+"."+pbField]; up {
			return deferred
		}
	}
	ent := model.GHEntity{Repo: e.Repo, Kind: KindPR, N: e.N}
	if pr.Author != nil {
		ent.Author = pr.Author.Login
	}
	if s.p.Auth == nil {
		s.alarm(k, e, AlarmWriteRefused, pbField, "no write authority", nil, nil, nil)
		return deferred
	}
	if why := s.p.Auth(ent, model.FieldPRBody); why != "" {
		s.alarm(k, e, AlarmWriteRefused, pbField, why, nil, nil, nil)
		return deferred
	}
	if s.writes >= MaxWrites {
		s.rewake(k, now.Add(PBSettle))
		return deferred
	}
	fr, err := s.readPR(e.Repo, e.N)
	if err != nil {
		s.logf("%s: read before the body write failed: %v (rendered next round)", k, err)
		return deferred
	}
	if hash12(fr.Body) != e.PB.Body {
		s.logf("%s: the body moved on GitHub since the read: rendered next round", k)
		s.rewake(k, now.Add(PBSettle))
		return deferred
	}
	if fr.More {
		s.alarm(k, e, AlarmWriteRefused, pbField, fmt.Sprintf("more than %d changed files: the sections they decide cannot be computed; not rendered", MaxPRFiles), nil, nil, nil)
		return deferred
	}
	formID := s.children[k]
	body, refs := prbody.Render(sc, prbody.Input{Values: F, ChangedPaths: fr.Paths, Author: fr.Author, FormID: formID, MainTemplateSHA: s.mainSHA(e.Repo), PR: e.N})
	if refs != nil {
		keep := slices.Clone(evidence)
		for _, r := range refs {
			key := AlarmWriteRefused + "." + pbAlarmField(r.Key)
			keep = append(keep, key)
			if _, up := e.Alarms[key]; !up {
				s.alarm(k, e, AlarmWriteRefused, pbAlarmField(r.Key), r.Rule, nil, nil, nil)
			}
		}
		if _, up := e.Alarms[AlarmUnmapped+"."+pbField]; up {
			keep = append(keep, AlarmUnmapped+"."+pbField)
		}
		clearPB(e, keep...)
		return deferred
	}
	// Prose of a body taken in that this render would drop: not written
	// until a slot holds each line, or a seat acks (#92s), judged on the
	// final form, the exact body (review B2, B3).
	if len(e.PB.Intake) > 0 {
		if len(B) > 0 && !e.PB.Narrowed {
			// a read into the form: the lines its own values carry are the seat's
			if bb, br := prbody.Render(sc, prbody.Input{Values: B, ChangedPaths: fr.Paths, Author: fr.Author, FormID: formID, MainTemplateSHA: s.mainSHA(e.Repo), PR: e.N}); br == nil {
				e.PB.Intake, e.PB.Narrowed = prbody.Unmapped(strings.Join(e.PB.Intake, "\n"), bb), true
			}
		}
		if lost := prbody.Unmapped(strings.Join(e.PB.Intake, "\n"), body); len(lost) > 0 {
			s.lose(k, e, lost)
			e.PB.LostAt = hF
			keep := append(slices.Clone(evidence), AlarmUnmapped+"."+pbField)
			clearPB(e, keep...)
			return deferred
		}
	}
	clearPB(e, evidence...)
	agree := func() {
		e.PB.Base, e.PB.Body, e.PB.Seen, e.PB.SeenAt, e.PB.Ours = mustJSON(F), hash12(body), "", time.Time{}, true
		e.PB.Intake, e.PB.LostAt, e.PB.Narrowed = nil, "", false
		e.PB.Style = 0
		if sc.Styled(e.N) {
			e.PB.Style = StyleEpoch
		}
	}
	if fr.Body == body {
		agree()
		return set
	}
	s.cur = k
	resp, err := s.mutate(updatePRBodyMutation, map[string]string{"p": fr.ID, "b": body})
	if err != nil {
		if refusedByGitHub(err) || retry(e, pbField) {
			s.alarm(k, e, AlarmWriteRefused, pbField, "GitHub refused the body edit: "+cut(err.Error(), 200), nil, nil, nil)
		} else {
			s.logf("%s: body edit failed: %v (retried next round)", k, err)
			s.rewake(k, now.Add(PBSettle))
		}
		return deferred
	}
	var back struct {
		UpdatePullRequest struct {
			PullRequest struct {
				Body string `json:"body"`
			} `json:"pullRequest"`
		} `json:"updatePullRequest"`
	}
	if json.Unmarshal(resp, &back) != nil || strings.ReplaceAll(back.UpdatePullRequest.PullRequest.Body, "\r\n", "\n") != body {
		s.alarm(k, e, AlarmWriteRefused, pbField, "the body read back after the edit is not the one written", nil, nil, nil)
		e.PB.Body = hash12(back.UpdatePullRequest.PullRequest.Body)
		if sc.Styled(e.N) {
			e.PB.Style = StyleEpoch // one write, an alarm, then stop: never restyled again round after round (#92g2)
		}
		e.PB.Edits = append(e.PB.Edits, now) // a write GitHub took: it counts toward the loop bound
		s.pbEdits[seatOf(fv)]++
		return deferred // not agreed: the form keeps no value the base lacks
	}
	settled(e, pbField)
	agree()
	e.PB.Edits = append(e.PB.Edits, now)
	s.pbEdits[seatOf(fv)]++
	s.logf("%s: body rendered and written (%d bytes)", k, len(body))
	return set
}

// pbPull reads GitHub's body into the form: the new base.
func (s *syncer) pbPull(k string, e *Entity, sc *prbody.Schema, body, ghHash, why string) json.RawMessage {
	p := prbody.Parse(sc, body)
	keep := []string{}
	for _, a := range p.Ambiguous {
		key := AlarmAmbiguous + "." + pbAlarmField(a.Key)
		keep = append(keep, key)
		s.alarm(k, e, AlarmAmbiguous, pbAlarmField(a.Key), a.Why+": left empty; fill it on the form", nil, nil, nil)
	}
	clearPB(e, keep...)
	e.PB.Pull, e.PB.PullBody, e.PB.Seen, e.PB.SeenAt = mustJSON(p.Values), ghHash, "", time.Time{}
	e.PB.Intake, e.PB.LostAt, e.PB.Narrowed = prbody.ProseLines(body), "", false
	s.logf("%s: %s (the base moves when the form shows it)", k, why)
	return mustJSON(p.Values)
}

// rewake asks for a write-only round of k at t (Reply.Rewake).
func (s *syncer) rewake(k string, t time.Time) {
	if s.rewakes == nil {
		s.rewakes = map[string]time.Time{}
	}
	if old, ok := s.rewakes[k]; !ok || t.Before(old) {
		s.rewakes[k] = t
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := slices.Collect(maps.Keys(m))
	sort.Strings(out)
	return out
}

// pbRewake renders the round's timed wakes for the reply.
func pbRewake(m map[string]time.Time) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, t := range m {
		out[k] = t.UTC().Format(time.RFC3339Nano)
	}
	return out
}

func seatOf(fv *formView) string {
	if fv == nil {
		return ""
	}
	return fv.seat
}
