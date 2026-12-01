package ghcache

import (
	"encoding/json"
	"fmt"
	"strings"

	praxisstd "github.com/gluck/ebac/internal/praxis"
	"github.com/gluck/ebac/sdk/disclose"
	"github.com/gluck/ebac/sdk/model"
)

// #71aa (11-30 23:50Z): praxis adopt wrote praxis.* on two issue forms and
// GitHub's bodies never changed: praxis keys were rendered only at create,
// no praxis key woke a round and no write path edited an issue body. Now a
// praxis change on an issue the ours login wrote re-renders its body
// (praxis.Render) and writes it, guarded: GitHub's body must still be the
// one the cache last rendered (or, before any, the one it last read);
// otherwise one conflict alarm and no write, until a seat acks it.

// PraxisAcked is Entity.PraxisSeen after a seat acks the body conflict: no
// hash of any praxis keys, so the next round renders (never seeds).
const PraxisAcked = "acked"

// FieldBodyAlarm is the alarm field of a body re-render (sync.alarm.<kind>.body).
const FieldBodyAlarm = "body"

// UpdateIssueBodyMutation sets an issue's body.
const UpdateIssueBodyMutation = `mutation($c:ID!,$b:String!){updateIssue(input:{id:$c,body:$b}){issue{body}}}`

func hasPraxis(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}"
}

// renderPraxisBody renders issue n's body from its form's praxis keys.
func renderPraxisBody(raw json.RawMessage, n int) (string, error) {
	var px map[string]any
	if err := json.Unmarshal(raw, &px); err != nil {
		return "", err
	}
	is, err := praxisstd.FromForm(map[string]any{"praxis": px})
	if err != nil {
		return "", err
	}
	is.Number = n
	r, err := praxisstd.Render(is, nil)
	if err != nil {
		return "", err
	}
	return r.Body, nil
}

// praxisBody writes the body the issue's praxis keys render, when they moved.
func (s *syncer) praxisBody(k string, e *Entity, pr *PR, G GH, F *GH, fv *formView, out *GH, auth func(string) string) {
	if e.Kind != KindIssue || fv == nil || !hasPraxis(fv.praxisRaw) {
		return
	}
	seen := hash12(string(fv.praxisRaw))
	body, err := renderPraxisBody(fv.praxisRaw, e.N)
	if err != nil {
		s.alarm(k, e, AlarmUnparseable, "praxis", "the praxis keys do not render: "+cut(err.Error(), 200), nil, nil, nil)
		e.PraxisSeen = seen // judged: not tried again until the praxis keys move
		return
	}
	delete(e.Alarms, AlarmUnparseable+".praxis")
	// Every refusal below records the keys as judged (review B1/N1): nothing
	// is retried, and no deep read is forced, until the praxis keys move or a
	// seat acks the conflict alarm.
	refuse := func(kind, detail string, form, gh any) {
		s.alarm(k, e, kind, FieldBodyAlarm, detail, nil, form, gh)
		e.PraxisSeen = seen
	}
	// An issue the cache created is seeded in Run step 4b (never rewritten for that alone).
	want := hash12(body)
	if want == G.Body.Hash {
		e.PraxisBody, e.PraxisSeen = want, seen // GitHub has the rendered body
		settled(e, FieldBodyAlarm)
		return
	}
	if seen == e.PraxisSeen {
		return // the praxis keys did not move since the body was rendered from them
	}
	expect := e.PraxisBody
	if expect == "" && F != nil {
		expect = F.Body.Hash // before any render: the body the cache last read
	}
	switch {
	case expect == "" || G.Body.Hash != expect:
		s.alarm(k, e, AlarmConflict, FieldBodyAlarm, "the issue body changed on GitHub outside praxis since the cache read it: not re-rendered (ack sync.alarm.conflict.body to render over it)", expect, want, G.Body.Hash)
		e.PraxisSeen = seen
		return
	case len(body) > MaxBodyBytes:
		refuse(AlarmWriteRefused, fmt.Sprintf("rendered body of %d bytes: GitHub takes at most %d", len(body), MaxBodyBytes), nil, nil)
		return
	}
	if why := auth(model.FieldIssueBody); why != "" {
		refuse(AlarmWriteRefused, why, nil, nil)
		return
	}
	if why := disclose.Disclosure(body); why != "" {
		refuse(AlarmWriteRefused, why, nil, nil)
		return
	}
	if s.writes >= MaxWrites {
		s.logf("%s: body re-render waits for the next round (cap %d writes per round)", k, MaxWrites)
		return
	}
	if pr == nil || pr.ID == "" {
		s.logf("%s: no node id read: body re-render waits", k)
		return
	}
	data, err := s.mutate(UpdateIssueBodyMutation, map[string]string{"c": pr.ID, "b": body})
	if err != nil {
		if refusedByGitHub(err) || retry(e, FieldBodyAlarm) {
			refuse(AlarmWriteRefused, "GitHub refused the body edit: "+cut(err.Error(), 200), nil, nil)
		} else {
			s.logf("%s: body edit failed: %v (retried next round)", k, err)
		}
		return
	}
	var ans struct {
		UpdateIssue struct {
			Issue struct {
				Body string `json:"body"`
			} `json:"issue"`
		} `json:"updateIssue"`
	}
	if json.Unmarshal(data, &ans) != nil || ans.UpdateIssue.Issue.Body != body {
		refuse(AlarmWriteRefused, "the body read back from GitHub is not the one written", want, hash12(ans.UpdateIssue.Issue.Body))
		return
	}
	out.Body = Sections(body)
	e.PraxisBody, e.PraxisSeen = want, seen
	settled(e, FieldBodyAlarm)
	s.logf("%s: body re-rendered from praxis (%d bytes)", k, len(body))
}
