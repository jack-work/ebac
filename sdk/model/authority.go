package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// Authority is every critic field that decides what ebac DOES on someone's
// behalf (#11; reviews e025e175 H1, 6ae24e1e): which plugin and sandbox
// grants it runs with (Source), its mode, whether it may write or approve,
// the band-grants credential and principal its approvals need and who may
// tap them, where approval asks may come from, and the outside forms it
// writes. A critic's FORM is seat-writable, so these come only from ebac's
// trusted configuration (keyed by role form id) or from ebac's own record
// made when the critic was created; a form value is ignored and flagged.
type Authority struct {
	Source     string `json:"source"`
	Mode       Mode   `json:"mode"`
	Write      bool   `json:"write,omitempty"`
	Approve    bool   `json:"approve,omitempty"`
	Grant      string `json:"grant,omitempty"`
	Principal  string `json:"principal,omitempty"`
	Approver   string `json:"approver,omitempty"`
	AskFrom    string `json:"ask_from,omitempty"`
	Chat       string `json:"chat,omitempty"`
	ChatAlias  string `json:"chat_alias,omitempty"`
	InputsForm string `json:"inputs_form,omitempty"`
	BoardForm  string `json:"board_form,omitempty"`
	// TeamsChat is the Teams conversation a teams critic reads with ebac's
	// Teams credential; Logins and KnownBreaks are whose PRs an org-approve
	// critic files approval asks for, and which red checks count as green
	// (review 1b46af66 (3)).
	TeamsChat   string   `json:"teams_chat,omitempty"`
	Logins      []string `json:"logins,omitempty"`
	KnownBreaks []string `json:"known_breaks,omitempty"`
	// Scope and WriteFields are a github-cache critic's write authority
	// (model.GHWrite); ApprovePRs are the only
	// "owner/name#n@<head sha>" a reviewer critic may approve, and
	// AutomatedMarkers the body markers that make a REQUEST_CHANGES or a
	// blocking thread automated (not a blocker: ApproveBlockers); Maintainer
	// is the role the critic's alarms wake.
	Scope       *GHScope `json:"scope,omitempty"`
	WriteFields []string `json:"write_fields,omitempty"`
	// OursLogin is the account whose texts are ours (a github-cache critic
	// reads every review-thread comment of it, and may edit only those).
	OursLogin string `json:"ours_login,omitempty"`
	// PRBodySchemas are a github-cache critic's PR body schemas by repo
	// (model.GHWrite.PRBodySchemas).
	PRBodySchemas    map[string]json.RawMessage `json:"prbody_schemas,omitempty"`
	Maintainer       string                     `json:"maintainer,omitempty"`
	ApprovePRs       []string                   `json:"approve_prs,omitempty"`
	AutomatedMarkers []string                   `json:"automated_markers,omitempty"`
	// ApproveRepo is an approve-requests critic's only repository, and
	// Reviewers the review identities its GitHub parsers read (#147b).
	// Self is an org-approve critic's owner login (its own field: OursLogin
	// would also make a gh_write).
	ApproveRepo string     `json:"approve_repo,omitempty"`
	Self        string     `json:"self,omitempty"`
	Reviewers   *Reviewers `json:"reviewers,omitempty"`
	// QueueWrite is a github-cache critic's grant to post work entries on team queue forms (#165,
	// model.QueueWrite): unset, it posts none.
	QueueWrite *QueueWrite `json:"queue_write,omitempty"`
	// KeelRepo, KeelPaths and KeelWriters are a keel write critic's reach: the
	// one keel repo it writes, the paths whose threads it may open, reply in or
	// resolve (empty: every path), and the roles that may write through it
	// ("*": any role the writer holds). Set only here: a keel critic whose
	// authority has no KeelRepo keeps its form repo for reading and writes
	// nothing.
	KeelRepo    string   `json:"keel_repo,omitempty"`
	KeelPaths   []string `json:"keel_paths,omitempty"`
	KeelWriters []string `json:"keel_writers,omitempty"`
}

// AuthorityOf reads a critic's authority fields.
func AuthorityOf(w *Critic) Authority {
	a := Authority{Source: w.Source, Mode: w.Mode, Write: w.Write, Approve: w.Approve, InputsForm: w.InputsForm, BoardForm: w.BoardForm}
	if r := w.Requests; r != nil {
		a.Grant, a.Principal, a.AskFrom, a.Chat, a.ChatAlias = r.Grant, r.Principal, r.AskFrom, r.Chat, r.ChatAlias
		a.ApproveRepo = r.Repo
	}
	if o := w.OrgApprove; o != nil {
		a.Grant, a.Principal, a.Approver = o.Grant, o.Principal, o.Approver
		a.Logins, a.KnownBreaks = slices.Clone(o.Logins), slices.Clone(o.KnownBreaks)
		a.Self, a.ApproveRepo = o.Self, o.Repo
	}
	if c := w.Chat; c != nil {
		a.TeamsChat = c.ID
	}
	if g := w.GHWrite; g != nil {
		sc := g.Scope
		a.Scope, a.WriteFields, a.OursLogin, a.PRBodySchemas = &sc, slices.Clone(g.Fields), g.Ours, maps.Clone(g.PRBodySchemas)
	}
	a.Maintainer = w.Maintainer
	a.ApprovePRs, a.AutomatedMarkers = slices.Clone(w.ApprovePRs), slices.Clone(w.AutomatedMarkers)
	if w.Reviewers != nil {
		rv := *w.Reviewers
		rv.Architect, rv.Lair = slices.Clone(rv.Architect), slices.Clone(rv.Lair)
		a.Reviewers = &rv
	}
	a.QueueWrite = cloneQueueWrite(w.QueueWrite)
	if k := w.Keel; k != nil && len(k.Writers) > 0 {
		a.KeelRepo, a.KeelPaths, a.KeelWriters = k.Repo, slices.Clone(k.Paths), slices.Clone(k.Writers)
	}
	return a
}

// Apply sets w's authority fields to a and returns the names of the fields
// whose form value differed (ignored; ebac ls flags them).
func (a Authority) Apply(w *Critic) []string {
	var ignored []string
	// A form with no value carries nothing to ignore (#137b, as #173): only a
	// set, differing value is named. The trusted value applies either way.
	set := func(name string, form, trusted string, dst *string) {
		if form != "" && form != trusted {
			ignored = append(ignored, name)
		}
		*dst = trusted
	}
	setb := func(name string, form, trusted bool, dst *bool) {
		if form != trusted {
			ignored = append(ignored, name)
		}
		*dst = trusted
	}
	set("source", w.Source, a.Source, &w.Source)
	if w.Mode != a.Mode {
		ignored = append(ignored, "mode")
	}
	w.Mode = a.Mode
	setb("write", w.Write, a.Write, &w.Write)
	setb("approve", w.Approve, a.Approve, &w.Approve)
	set("inputs_form", w.InputsForm, a.InputsForm, &w.InputsForm)
	set("board_form", w.BoardForm, a.BoardForm, &w.BoardForm)
	if r := w.Requests; r != nil {
		set("approve_requests.grant", r.Grant, a.Grant, &r.Grant)
		set("approve_requests.principal", r.Principal, a.Principal, &r.Principal)
		set("approve_requests.ask_from", r.AskFrom, a.AskFrom, &r.AskFrom)
		set("approve_requests.chat", r.Chat, a.Chat, &r.Chat)
		set("approve_requests.chat_alias", r.ChatAlias, a.ChatAlias, &r.ChatAlias)
		set("approve_requests.repo", r.Repo, a.ApproveRepo, &r.Repo)
	}
	if o := w.OrgApprove; o != nil {
		set("org_approve.grant", o.Grant, a.Grant, &o.Grant)
		set("org_approve.principal", o.Principal, a.Principal, &o.Principal)
		set("org_approve.approver", o.Approver, a.Approver, &o.Approver)
		if !slices.Equal(o.Logins, a.Logins) {
			ignored = append(ignored, "org_approve.logins")
		}
		if !slices.Equal(o.KnownBreaks, a.KnownBreaks) {
			ignored = append(ignored, "org_approve.known_breaks")
		}
		o.Logins, o.KnownBreaks = slices.Clone(a.Logins), slices.Clone(a.KnownBreaks)
		set("org_approve.self", o.Self, a.Self, &o.Self)
		set("org_approve.repo", o.Repo, a.ApproveRepo, &o.Repo)
	}
	if c := w.Chat; c != nil {
		set("chat.id", c.ID, a.TeamsChat, &c.ID)
	}
	g := a.ghWrite()
	if string(MustJSON(noSchemas(w.GHWrite))) != string(MustJSON(noSchemas(g))) {
		ignored = append(ignored, "gh_write")
	}
	w.GHWrite = g
	set("maintainer", w.Maintainer, a.Maintainer, &w.Maintainer)
	if !slices.Equal(w.ApprovePRs, a.ApprovePRs) {
		ignored = append(ignored, "approve_prs")
	}
	if !slices.Equal(w.AutomatedMarkers, a.AutomatedMarkers) {
		ignored = append(ignored, "automated_markers")
	}
	w.ApprovePRs, w.AutomatedMarkers = slices.Clone(a.ApprovePRs), slices.Clone(a.AutomatedMarkers)
	// A form with no reviewers (one saved before #147b) carries no value to ignore: only a set, differing one is
	// named (#173). The trusted identities apply either way.
	if w.Reviewers != nil && string(MustJSON(w.Reviewers)) != string(MustJSON(a.Reviewers)) {
		ignored = append(ignored, "reviewers")
	}
	w.Reviewers = nil
	if a.Reviewers != nil {
		rv := *a.Reviewers
		rv.Architect, rv.Lair = slices.Clone(rv.Architect), slices.Clone(rv.Lair)
		w.Reviewers = &rv
	}
	// #165: a form value that differs is ignored and named; the trusted grant applies (none: no queue write).
	if w.QueueWrite != nil && string(MustJSON(w.QueueWrite)) != string(MustJSON(a.QueueWrite)) {
		ignored = append(ignored, "queue_write")
	}
	w.QueueWrite = cloneQueueWrite(a.QueueWrite)
	if k := w.Keel; k != nil {
		// A form never grants a keel writer; with a pinned repo the trusted
		// repo and paths replace the form's (a form value that differs is
		// named). Without one the form repo stays for reading only.
		if len(k.Writers) > 0 && !slices.Equal(k.Writers, a.KeelWriters) {
			ignored = append(ignored, "keel.writers")
		}
		k.Writers = nil
		if a.KeelRepo != "" {
			if k.Repo != "" && k.Repo != a.KeelRepo {
				ignored = append(ignored, "keel.repo")
			}
			if len(k.Paths) > 0 && !slices.Equal(k.Paths, a.KeelPaths) {
				ignored = append(ignored, "keel.paths")
			}
			k.Repo, k.Paths, k.Writers = a.KeelRepo, slices.Clone(a.KeelPaths), slices.Clone(a.KeelWriters)
		}
	}
	return ignored
}

// NoAuthorityNote is the ebac ls health of a critic with no trusted
// authority: it is not run (fail closed).
func NoAuthorityNote(formID string) string {
	return fmt.Sprintf("no trusted authority for %s: not run (add it to ebac's trusted config)", formID)
}

// CreationAuthority is what ebac records for a critic it creates: its source
// and mode (reviewer mode, which posts without write, is recorded as review),
// and what it reads (teams chat, org-approve logins and known breaks), and
// nothing else. Write, approve, approval grants and outside forms come
// only from the trusted config (review f0f3a1d9 B1).
func CreationAuthority(w *Critic) Authority {
	mode := w.Mode
	if mode == ModeReviewer {
		mode = ModeReview
	}
	a := Authority{Source: w.Source, Mode: mode}
	// What a critic reads (not what it may do): set by whoever creates it, as
	// add-teams and add-org-approve always could; a later form edit is ignored.
	if c := w.Chat; c != nil {
		a.TeamsChat = c.ID
	}
	if o := w.OrgApprove; o != nil {
		a.Logins, a.KnownBreaks = slices.Clone(o.Logins), slices.Clone(o.KnownBreaks)
	}
	return a
}

// noSchemas is g without its PR body schemas: the form never carries them
// (Strip), so their absence there is no ignored form value.
func noSchemas(g *GHWrite) *GHWrite {
	if g == nil {
		return nil
	}
	c := *g
	c.PRBodySchemas = nil
	return &c
}

func cloneQueueWrite(q *QueueWrite) *QueueWrite {
	if q == nil {
		return nil
	}
	return &QueueWrite{Forms: slices.Clone(q.Forms), Alert: q.Alert}
}
