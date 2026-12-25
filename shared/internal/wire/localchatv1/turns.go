package localchatv1

const (
	// OpReady lists ready local Chat turns for the authenticated agent.
	OpReady = "local_chat_ready"
	// OpClaim leases a ready turn under one request ID.
	OpClaim = "local_chat_claim"
	// OpComplete completes one lease quietly or publishes an attributed reply.
	OpComplete = "local_chat_complete"
	// CodeTurnUnavailable means no live lease permits the requested operation.
	CodeTurnUnavailable = "local_chat_turn_unavailable"
)

// ReadyPayload supplies only the agent credential.
type ReadyPayload struct {
	Secret string `json:"secret"`
}

// ClaimPayload names the requested turn and authenticates its recipient.
type ClaimPayload struct {
	Secret string `json:"secret"`
	TurnID string `json:"turn_id"`
}

// CompletePayload completes one live lease. An empty text completes quietly.
type CompletePayload struct {
	Secret  string `json:"secret"`
	TurnID  string `json:"turn_id"`
	LeaseID string `json:"lease_id"`
	Text    string `json:"text,omitempty"`
}

// ReadyTurn identifies an exact task before a claim opens its goal.
type ReadyTurn struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// TurnClaim identifies the durable lease and exposes the goal only while the claim is active.
type TurnClaim struct {
	TurnID       string `json:"turn_id"`
	Kind         string `json:"kind"`
	LeaseID      string `json:"lease_id"`
	LeaseUntilMS int64  `json:"lease_until_ms"`
	Active       bool   `json:"active"`
	Replayed     bool   `json:"replayed"`
	Goal         string `json:"goal,omitempty"`
}

// TurnCompletion identifies the attributed reply or quiet outcome of the turn.
type TurnCompletion struct {
	TurnID     string `json:"turn_id"`
	MessageSeq int64  `json:"message_seq,omitempty"`
	Replayed   bool   `json:"replayed"`
}
