package model

import "time"

// Spend is what one round spent on one limit, with the upstream's own
// account-wide view when it reported one.
type Spend struct {
	Limit     string    `json:"limit"`
	N         float64   `json:"n"`
	Remaining int       `json:"remaining"`         // -1 = not reported
	ResetAt   time.Time `json:"reset_at,omitzero"` // zero = not reported
	// Calls is how many upstream calls N covers (GraphQL: the calls that
	// spent N points; REST: N itself). 0 = not reported (an older plugin).
	Calls int `json:"calls,omitempty"`
}

// RoundCost is what one critic round cost: the upstream
// spend its plugin reported, the figaro writes the core made for it, the
// figaro daemon's resident memory around the round and its wall time. The
// core writes one per round to the critic's cost log and keeps the last on
// the critic's runtime (cost_last).
type RoundCost struct {
	At            time.Time `json:"at"`
	Critic        string    `json:"critic"`
	Source        string    `json:"source,omitempty"`
	Round         int       `json:"round"`
	WallMS        int64     `json:"wall_ms"`
	GraphQLCalls  int       `json:"graphql_calls"`
	GraphQLPoints float64   `json:"graphql_points"`
	RESTCalls     int       `json:"rest_calls"`
	// FormsWritten counts figaro form writes: commits that changed a child,
	// board or role-form key (a no-op patch is not counted) and the critic
	// form's own round and runtime saves; Minted and Retired count child forms.
	FormsWritten int `json:"forms_written"`
	Minted       int `json:"minted"`
	Retired      int `json:"retired"`
	// RSSBeforeKB and RSSAfterKB are figarod's VmRSS around the round (0: not
	// readable).
	RSSBeforeKB int64  `json:"figarod_rss_before_kb"`
	RSSAfterKB  int64  `json:"figarod_rss_after_kb"`
	Error       string `json:"error,omitempty"`
}

// CostDay is one critic's roll-up of one UTC day of RoundCost lines.
type CostDay struct {
	Day           string  `json:"day"`
	Critic        string  `json:"critic"`
	Rounds        int     `json:"rounds"`
	Failed        int     `json:"failed"`
	WallMS        int64   `json:"wall_ms"`
	GraphQLCalls  int     `json:"graphql_calls"`
	GraphQLPoints float64 `json:"graphql_points"`
	RESTCalls     int     `json:"rest_calls"`
	FormsWritten  int     `json:"forms_written"`
	Minted        int     `json:"minted"`
	Retired       int     `json:"retired"`
	RSSMaxKB      int64   `json:"figarod_rss_max_kb"`
}
