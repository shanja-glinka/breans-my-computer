package worksqlite

import (
	"encoding/json"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// sessionParticipantsColumn is the stored form of the settings of the session of single participants of a work (IMPL-072, D-148): their
// JSON list, or the empty string when the work sets none, so a row written before them and a work without them read alike.
func sessionParticipantsColumn(l work.Limits) string {
	if len(l.SessionParticipants) == 0 {
		return ""
	}
	b, err := json.Marshal(l.SessionParticipants)
	if err != nil {
		// A list of strings and numbers always encodes; an empty column would only drop the settings, never invent one.
		return ""
	}
	return string(b)
}

// readSessionParticipants reads the column back. A column that does not decode, or holds settings out of their bounds or order, is
// refused rather than trusted: every write passes work.Limits.CheckFlow, so such a value is damage.
func readSessionParticipants(raw string) ([]work.SessionSetting, error) {
	if raw == "" {
		return nil, nil
	}
	var list []work.SessionSetting
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("the settings of the session of participants do not decode: %w", err)
	}
	if err := work.CheckSessionParticipants(list); err != nil {
		return nil, fmt.Errorf("the settings of the session of participants: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list, nil
}
