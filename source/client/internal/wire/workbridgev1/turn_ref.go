package workbridgev1

// TurnRef identifies a Work turn for telemetry across the dispatch boundary.
type TurnRef struct {
	WorkID             string `json:"workId"`
	ExecutionRequestID string `json:"executionRequestId"`
}

// Valid reports whether both identifiers are present and within the bridge bound.
func (r TurnRef) Valid() bool {
	return r.WorkID != "" && len(r.WorkID) <= MaxIDBytes &&
		r.ExecutionRequestID != "" && len(r.ExecutionRequestID) <= MaxIDBytes
}
