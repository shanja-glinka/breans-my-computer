package wire

// HistoricalBehavior is compact numeric identity, without instructions or source bodies.
type HistoricalBehavior struct {
	Version        int64  `json:"version"`
	ProfileID      string `json:"profileId,omitempty"`
	ProfileVersion *int64 `json:"profileVersion,omitempty"`
	SourceID       string `json:"sourceId,omitempty"`
	SourceVersion  *int64 `json:"sourceVersion,omitempty"`
	ProfileMode    string `json:"profileMode,omitempty"`
}

// AnswerPassport transports retained historical evidence; domain validation remains mandatory.
type AnswerPassport struct {
	V                 int      `json:"v"`
	Route             string   `json:"route"`
	Coverage          string   `json:"coverage"`
	Executor          string   `json:"executor,omitempty"`
	RequestedModel    string   `json:"requestedModel,omitempty"`
	RequestedEffort   string   `json:"requestedEffort,omitempty"`
	ReportedModel     string   `json:"reportedModel,omitempty"`
	ReportedEffort    string   `json:"reportedEffort,omitempty"`
	RuntimeVerified   bool     `json:"runtimeVerified,omitempty"`
	RuntimeEvidence   string   `json:"runtimeEvidence"`
	BehaviorVersion   *int64   `json:"behaviorVersion,omitempty"`
	BehaviorEvidence  string   `json:"behaviorEvidence"`
	ProfileID         string   `json:"profileId,omitempty"`
	ProfileVersion    *int64   `json:"profileVersion,omitempty"`
	SourceID          string   `json:"sourceId,omitempty"`
	SourceVersion     *int64   `json:"sourceVersion,omitempty"`
	ProfileMode       string   `json:"profileMode,omitempty"`
	PackageDelivery   string   `json:"packageDelivery"`
	ContextRevisionID string   `json:"contextRevisionId,omitempty"`
	ContextMode       string   `json:"contextMode,omitempty"`
	Channel           string   `json:"channel"`
	ChannelEvidence   string   `json:"channelEvidence"`
	Limitations       []string `json:"limitations"`
}

// NativeRuntime carries journal-reported values, not requested launch defaults.
type NativeRuntime struct {
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	JournalVersion string `json:"journalVersion"`
}

// NativeDelivery binds compact evidence to distinct task, host command and native identities.
type NativeDelivery struct {
	V               int            `json:"v"`
	TaskID          string         `json:"taskId"`
	HostCommandID   string         `json:"hostCommandId"`
	SessionID       string         `json:"sessionId"`
	NativeSessionID string         `json:"nativeSessionId,omitempty"`
	NativeTurnID    string         `json:"nativeTurnId,omitempty"`
	ScopeDigest     string         `json:"scopeDigest,omitempty"`
	Passport        AnswerPassport `json:"passport"`
}
