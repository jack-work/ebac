package poll

import "encoding/json"

// #165 red: the core has no queue write yet (a queue write is not recognised; nothing judged or landed).
func queuePatch(cur map[string]json.RawMessage, key string, entry json.RawMessage) (map[string]json.RawMessage, string) {
	return nil, ""
}
