package model

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// Reviews on keel (see the keel source): the review key and the verdicts,
// shared by the CLI that stamps them, the core that verifies them and the
// plugin that derives review_state.

// KeelReviewConfig is written only by `ebac review` (stamped).
type KeelReviewConfig struct {
	Doc       string   `json:"doc"`
	Ref       string   `json:"ref"`
	Head      string   `json:"head,omitempty"`
	Reviewers []string `json:"reviewers,omitempty"`
	// AuthorRole is the doc's author side: its holder (and forks) may not
	// record a verdict.
	AuthorRole string `json:"author_role,omitempty"`
	ByAria     string `json:"by_aria,omitempty"`
	At         string `json:"at,omitempty"`
	Stamp      string `json:"stamp,omitempty"`
}

// KeelConfigStampFields are the stamped fields of a review key, in order.
func KeelConfigStampFields(formID, critic, repo string, c KeelReviewConfig) []string {
	return append([]string{"review", formID, critic, repo, c.Ref, c.Head, c.Doc, c.AuthorRole, c.ByAria, c.At}, c.Reviewers...)
}

// KeelVerdict is written only by `ebac verdict` (stamped).
type KeelVerdict struct {
	Verdict  string `json:"verdict"`
	Ref      string `json:"ref,omitempty"`
	Rev      string `json:"rev,omitempty"`
	At       string `json:"at,omitempty"`
	ByAria   string `json:"by_aria,omitempty"`
	Note     string `json:"note,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Doc      string `json:"doc,omitempty"`
	RoleForm string `json:"role_form,omitempty"`
	Stamp    string `json:"stamp,omitempty"`
}

// KeelVerdictStampFields are the stamped fields of a verdict, in order.
func KeelVerdictStampFields(formID, critic, role string, v KeelVerdict) []string {
	return []string{"verdict", formID, critic, v.Repo, v.Ref, v.Doc, v.Rev, role, v.RoleForm, v.Verdict, v.At, v.ByAria, v.Note}
}

// KeelReviewCheckKey is the request key the core fills for a keel review.
const KeelReviewCheckKey = "review_check"

// KeelReviewCheck is the core's verification, per round.
type KeelReviewCheck struct {
	// Config: the review key's stamp verifies over this critic.
	Config bool                     `json:"config"`
	Roles  map[string]KeelRoleCheck `json:"roles,omitempty"`
	// SeatHolds are the named reviewers the critic's seat may record a
	// verdict as.
	SeatHolds []string `json:"seat_holds,omitempty"`
	// Link says why a reviewer critic's review_of is not followed.
	Link string `json:"link,omitempty"`
}

type KeelRoleCheck struct {
	Valid bool   `json:"valid"`
	Why   string `json:"why,omitempty"`
}

var (
	keelRefRe  = regexp.MustCompile(`^refs/(heads|scratch|dev)/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	keelHeadRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

func KeelReviewRefOK(ref string) error {
	if len(ref) > 200 || !keelRefRe.MatchString(ref) {
		return fmt.Errorf("ref %q: want refs/heads/<name>, refs/scratch/<name> or refs/dev/<name>, segments of [A-Za-z0-9._-]", ref)
	}
	for _, seg := range strings.Split(ref, "/") {
		if strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, ".lock") || strings.Contains(seg, "..") {
			return fmt.Errorf("ref %q: segment %q is not a plain name", ref, seg)
		}
	}
	return nil
}

func KeelHeadOK(sha string) bool { return keelHeadRe.MatchString(sha) }

func KeelDocOK(doc string) error {
	if doc == "" || strings.Contains(doc, ",") || strings.Contains(doc, "\x00") || path.Clean(doc) != doc ||
		strings.HasPrefix(doc, "/") || doc == "." || doc == ".." || strings.HasPrefix(doc, "../") {
		return fmt.Errorf("doc %q: want a clean repo path with no comma, as keel names it", doc)
	}
	for _, seg := range strings.Split(doc, "/") {
		if seg == ".git" {
			return fmt.Errorf("doc %q: want a clean repo path with no comma, as keel names it", doc)
		}
	}
	return nil
}
