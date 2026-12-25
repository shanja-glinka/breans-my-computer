package desktoptool

import "encoding/json"

type desktopApplication struct {
	PID    int    `json:"pid"`
	Name   string `json:"name"`
	Bundle string `json:"bundle_id"`
}

// desktopEntries accepts the standalone tool's named inventory and earlier array replies.
func desktopEntries[T any](raw json.RawMessage, field string) ([]T, error) {
	var inventory map[string]json.RawMessage
	if json.Unmarshal(raw, &inventory) == nil {
		raw = inventory[field]
	}
	var items []T
	err := json.Unmarshal(raw, &items)
	return items, err
}
