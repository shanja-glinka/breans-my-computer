package worksqlite

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// encodeHandoff returns the column text of the handoff of an attempt (IMPL-072, D-148): one JSON object, or "" for none.
func encodeHandoff(h *work.Handoff) (string, error) {
	if h == nil {
		return "", nil
	}
	// Without the escapes of HTML a text keeps its bytes; the bound of the column holds even a text whose every character is escaped.
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(h); err != nil {
		return "", fmt.Errorf("encode handoff: %w", err)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// decodeHandoff reads the column text of the handoff of an attempt: "" is none. A text that is not a handoff is an error: the column is written only
// by encodeHandoff, so such a text is a database edited by hand and the work is not loaded from it.
func decodeHandoff(text string) (*work.Handoff, error) {
	if text == "" {
		return nil, nil
	}
	var h work.Handoff
	if err := json.Unmarshal([]byte(text), &h); err != nil {
		return nil, fmt.Errorf("decode handoff: %w", err)
	}
	return &h, nil
}
