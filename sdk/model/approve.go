package model

// SourceApprove is the approve path for a sandboxed principal that holds no
// GHE credential (the owner's approval endpoint): it writes requests.<id> on
// the critic's inputs form, and the plugin (ebac-approve) posts an APPROVE
// review on its one repository only after every check passes, writing
// requests.<id>.result. Its configuration lives on ebac's own role form,
// which the requester cannot write; the repository comes from the fleet's
// trusted config only (Repo, #147b), and the review event is a code constant.
const SourceApprove = "approve-requests"

// ApproveWatch is an approve-requests critic's configuration.
type ApproveWatch struct {
	// Chat is the Teams chat id the ask must be in; ChatAlias the value a
	// request's chat field must carry (e.g. "asker").
	Chat      string `json:"chat"`
	ChatAlias string `json:"chat_alias"`
	// AskFrom is the Teams sender id the ask must come from (8:orgid:<guid>).
	AskFrom string `json:"ask_from"`
	// Grant is the band-grants credential that must be live for Principal
	// (band-grants' principal name, as stored in grants.json).
	Grant     string `json:"grant"`
	Principal string `json:"principal"`
	// PingTo is the role (@form) told one line per approve.
	PingTo string `json:"ping_to"`
	// Repo is the only repository ("owner/name") this critic may approve
	// in, from the trusted config only (Authority.ApproveRepo; #147b).
	Repo string `json:"repo,omitempty"`
	// AskName is the asker's name in the review body and the ping
	// ("A. Asker"); empty: the chat alias.
	AskName string `json:"ask_name,omitempty"`
}

// Asker is who the review body says asked.
func (w *ApproveWatch) Asker() string {
	if w.AskName != "" {
		return w.AskName
	}
	return w.ChatAlias
}
