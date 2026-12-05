package model

import (
	"crypto/sha256"
	"encoding/json"
	"regexp"
	"slices"
)

// QueueWrite is a github-cache critic's authority to post work entries on
// regiment queue forms (#165, August auto-requeue): the only forms it may
// write, by full @id. It comes from ebac's trusted configuration only
// (Authority.Apply); a form-held copy is ignored and flagged. Unset: no
// queue write at all (fail closed).
type QueueWrite struct {
	Forms []string `json:"forms"`
	// Alert is the role the core alerts, once a day, naming the entries it skipped past QueueMaxPerDay on a form
	// (#165b; "": skipped silently, the sync's alarm only).
	Alert string `json:"alert,omitempty"`
}

// Allows reports whether form is one the grant lists.
func (q *QueueWrite) Allows(form string) bool {
	return q != nil && form != "" && slices.Contains(q.Forms, form)
}

// A queue form's entries follow its contract v0: queue.<id>, the id two
// hyphenated lowercase words, unique on the form.
var (
	QueueEntryKeyRe = regexp.MustCompile(`^queue\.[a-z]+-[a-z]+$`)
	QueueFormRe     = regexp.MustCompile(`^@[0-9a-f]{32}$`)
	PraxisIDRe      = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// The results the core records for a queue write (Runtime.QueueResults):
// landed (written), exists (an entry for the same praxis id is already
// there: nothing written), or refused:<reason>.
const (
	QueueLanded  = "landed"
	QueueExists  = "exists"
	QueueRefused = "refused:"
	// QueueError: the store failed (the queue form unreadable or gone): nothing written; the plugin retries.
	QueueError = "error:"

	QueueNoGrant   = "no-grant"   // no trusted queue_write
	QueueNotListed = "not-listed" // the form is not in the grant
	QueueBadShape  = "bad-shape"  // other targets or fields set, or not exactly one entry
	QueueBadKey    = "bad-key"    // the key is not the praxis id's queue.<word>-<word>
	QueueBadEntry  = "bad-entry"  // not an object, or no praxis id, or not kind work / state posted
	QueueCollision = "collision"  // the key holds another praxis id's entry: never overwritten
	QueueBadForm   = "bad-form"   // the form is no v0 queue form, or its queue key is not an object: never replaced
	QueueBadField  = "bad-field"  // a key outside QueueEntryFields, or a value of another type
	QueueTooBig    = "too-big"    // the entry is over QueueEntryMax bytes
	QueueOverCap   = "over-cap"   // past QueueMaxPerReply queue writes in one reply
	QueueOverDay   = "over-day"   // past QueueMaxPerDay entries landed on the form this UTC day (#165b)
	QueueNoSource  = "no-source"  // source or requested_by missing, or not naming the critic (#165b)
)

// QueueEntryFields are the only keys a work entry may carry (exactly as the GitHub cache writes them), each with
// its JSON type: "string", or "integer" (a whole number). The core stores the entry re-encoded from these alone.
var QueueEntryFields = map[string]string{
	"kind": "string", "state": "string", "state_at": "string", "title": "string", "praxis_id": "string", "issue": "integer",
	"url": "string", "repo": "string", "source": "string", "owner": "string", "requested_by": "string", "priority": "integer",
	"by": "string", "acceptance": "string", "parent": "string",
}

// QueueEntryMax bounds one work entry (bytes, as stored); QueueMaxPerReply the queue writes of one reply.
const (
	QueueEntryMax    = 1024
	QueueMaxPerReply = 20
	// QueueMaxPerDay bounds the entries the core lands on one queue form per UTC day (#165b, the queue owner's
	// condition): past it nothing is written and the grant's Alert is told once that day.
	QueueMaxPerDay = 10
)

// QueueEntryKey is the queue key of the work entry for praxis id: two words
// derived from the id's sha256, so a replay names the same entry.
func QueueEntryKey(praxisID string) string {
	h := sha256.Sum256([]byte(praxisID))
	return "queue." + queueWords[h[0]] + "-" + queueWords[h[1]]
}

// QueueEntryPraxisID is the praxis_id an entry value carries ("" if none).
func QueueEntryPraxisID(v json.RawMessage) string {
	var e struct {
		PraxisID string `json:"praxis_id"`
	}
	if json.Unmarshal(v, &e) != nil {
		return ""
	}
	return e.PraxisID
}

// queueWords are the 256 words of a queue entry id (lowercase letters only).
var queueWords = [256]string{
	"acorn", "alder", "amber", "anchor", "anvil", "apple", "apricot", "arbor", "arch", "aspen", "aster", "atlas", "attic", "aurora", "autumn", "azure",
	"badger", "bamboo", "banjo", "barley", "basil", "basin", "beacon", "beaver", "bell", "berry", "birch", "bison", "blossom", "bluff", "bonnet", "boulder",
	"bramble", "breeze", "brick", "bridge", "brook", "buckle", "bugle", "burrow", "cabin", "cactus", "camel", "canal", "candle", "canyon", "capstan", "cargo",
	"cedar", "cellar", "chalk", "chapel", "cherry", "chestnut", "cider", "cinder", "clover", "cobble", "comet", "copper", "coral", "cottage", "crane", "creek",
	"cricket", "crown", "cypress", "daisy", "delta", "dew", "dingo", "dolphin", "dove", "dune", "eagle", "ember", "elm", "falcon", "fennel", "fern",
	"ferry", "fig", "finch", "fjord", "flint", "forge", "fox", "frost", "garnet", "gecko", "geyser", "ginger", "glacier", "glade", "granite", "grove",
	"gull", "harbor", "harp", "hazel", "heath", "hedge", "heron", "hickory", "hill", "holly", "honey", "hornet", "ibis", "iris", "island", "ivy",
	"jade", "jasper", "juniper", "kelp", "kestrel", "kettle", "kiln", "kite", "lagoon", "lantern", "larch", "lark", "laurel", "ledge", "lemon", "lichen",
	"lily", "linden", "lotus", "lynx", "maple", "marble", "marsh", "meadow", "mesa", "mill", "mint", "moss", "moth", "nectar", "nettle", "nutmeg",
	"oak", "oasis", "ocean", "olive", "onyx", "orchid", "osprey", "otter", "owl", "oyster", "palm", "panda", "pebble", "pecan", "pelican", "pepper",
	"pine", "plum", "pond", "poplar", "poppy", "prairie", "quail", "quarry", "quartz", "quill", "rabbit", "raven", "reed", "ridge", "river", "robin",
	"rook", "rose", "rowan", "ruby", "saffron", "sage", "salmon", "sapphire", "sequoia", "shale", "shell", "shore", "sierra", "silver", "slate", "sparrow",
	"spruce", "squirrel", "starling", "stone", "summit", "swallow", "swan", "sycamore", "tamarind", "teal", "thistle", "thrush", "thyme", "tide", "timber", "topaz",
	"torch", "tulip", "tundra", "valley", "velvet", "violet", "walnut", "warbler", "wasp", "willow", "wren", "yarrow", "yew", "zephyr", "zinnia", "badlands",
	"bay", "bluebell", "brine", "canopy", "cliff", "cloud", "cove", "crag", "dale", "dusk", "estuary", "fable", "field", "fold", "glen", "gorge",
	"haven", "inlet", "knoll", "lake", "loch", "moor", "nook", "orchard", "peak", "pier", "rapids", "reef", "shoal", "spring", "strait", "vale",
}

// QueueDay is one queue form's UTC day as the core counts it (#165b): the entries it landed, the praxis ids it
// skipped past QueueMaxPerDay, and whether the grant's Alert was told.
type QueueDay struct {
	Day     string   `json:"day"`
	Posted  int      `json:"posted"`
	Skipped []string `json:"skipped,omitempty"`
	Alerted bool     `json:"alerted,omitempty"`
}
