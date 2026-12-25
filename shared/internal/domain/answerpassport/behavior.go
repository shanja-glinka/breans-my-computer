package answerpassport

// HistoricalBehavior is immutable numeric identity of a selected behavior.
// It excludes instructions, traits, source bodies and imitation examples.
type HistoricalBehavior struct {
	Version        int64  `json:"version"`
	ProfileID      string `json:"profileId,omitempty"`
	ProfileVersion *int64 `json:"profileVersion,omitempty"`
	SourceID       string `json:"sourceId,omitempty"`
	SourceVersion  *int64 `json:"sourceVersion,omitempty"`
	ProfileMode    string `json:"profileMode,omitempty"`
}
