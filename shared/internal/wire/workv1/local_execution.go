package workv1

const (
	// OpAgentReady lists only tasks currently claimable by the authenticated local agent.
	OpAgentReady = "agent_ready"
	// OpAgentClaim starts an attempt of the local agent's ready item.
	OpAgentClaim = "agent_claim"
	// OpAgentSubmit records the result of the local agent's claim.
	OpAgentSubmit = "agent_submit"
	// OpAgentReview delivers the verdict of the agent's own local review claim.
	OpAgentReview = "agent_review"
	// OpAgentEnd reports failure, uncertainty or a confirmed stop of a local claim.
	OpAgentEnd = "agent_end"
)

const (
	// AgentClaimAcquired means the command acquired an attempt, including one that has since ended.
	AgentClaimAcquired = "acquired"
	// AgentClaimNotAcquired means no attempt started. A new attempt uses a new command ID.
	AgentClaimNotAcquired = "not_acquired"
)

// MaxAgentReadyPage bounds a page of readiness records.
const MaxAgentReadyPage = 20

// AgentReadyPage contains only ready task identities of the scoped native agent.
type AgentReadyPage struct {
	Items     []AgentReadyItem `json:"items"`
	NextAfter int64            `json:"next_after_seq"`
	HasMore   bool             `json:"has_more"`
}

// AgentReadyItem is the local task identity and revision to claim.
type AgentReadyItem struct {
	ID          string `json:"id"`
	Role        string `json:"role,omitempty"`
	Review      bool   `json:"review,omitempty"`
	Revision    int64  `json:"revision"`
	AcceptedSeq int64  `json:"accepted_seq"`
}

// AgentClaimPayload names the current ready task revision.
type AgentClaimPayload struct {
	Secret           string `json:"secret"`
	ItemID           string `json:"item_id"`
	ExpectedRevision int64  `json:"expected_revision"`
}

// AgentClaim identifies the durable attempt. Only a current claim includes
// its goal and frozen data.
type AgentClaim struct {
	ItemID             string `json:"item_id"`
	Status             string `json:"status"`
	Retryable          bool   `json:"retryable,omitempty"`
	ExecutionRequestID string `json:"execution_request_id,omitempty"`
	AttemptID          string `json:"attempt_id,omitempty"`
	Generation         int64  `json:"generation,omitempty"`
	State              string `json:"state,omitempty"`
	Outcome            string `json:"outcome,omitempty"`
	Review             bool   `json:"review,omitempty"`
	Current            bool   `json:"current"`
	Goal               string `json:"goal,omitempty"`
	Context            string `json:"context,omitempty"`
	Role               string `json:"role,omitempty"`
}

// AgentSubmitPayload carries a structured result supplied by the native agent.
type AgentSubmitPayload struct {
	Secret             string   `json:"secret"`
	ExecutionRequestID string   `json:"execution_request_id"`
	Text               string   `json:"text"`
	Evidence           []string `json:"evidence,omitempty"`
}

// AgentReviewPayload carries the verdict of a native review claim.
type AgentReviewPayload struct {
	Secret             string `json:"secret"`
	ExecutionRequestID string `json:"execution_request_id"`
	Verdict            string `json:"verdict"`
	Remarks            string `json:"remarks,omitempty"`
}

// AgentEndPayload reports what the native executor knows about a local claim.
type AgentEndPayload struct {
	Secret             string `json:"secret"`
	ExecutionRequestID string `json:"execution_request_id"`
	Outcome            string `json:"outcome"`
	Reason             string `json:"reason,omitempty"`
}
