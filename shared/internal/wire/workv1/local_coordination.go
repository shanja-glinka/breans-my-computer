package workv1

const (
	// OpAgentCoordination reads the selected cooperator's visible tasks.
	OpAgentCoordination = "agent_coordination"
	// OpAgentAssign reassigns an eligible task under its current revision.
	OpAgentAssign = "agent_assign"
	// OpAgentDelegate hands a new part to another member under a Work task.
	OpAgentDelegate = "agent_delegate"
)

// MaxCoordinationPage bounds a page whose items include task goals.
const MaxCoordinationPage = 20

// AgentCoordinationPayload reads a page of the local cooperator's tasks.
type AgentCoordinationPayload struct {
	Secret string `json:"secret"`
	After  int64  `json:"after_seq,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// AgentAssignPayload gives the chosen team agent the current role of an item.
type AgentAssignPayload struct {
	Secret           string `json:"secret"`
	ItemID           string `json:"item_id"`
	AssigneeID       string `json:"assignee_id"`
	ExpectedRevision int64  `json:"expected_revision"`
}

// AgentDelegatePayload gives a new task part to one ordinary team agent.
type AgentDelegatePayload struct {
	Secret           string `json:"secret"`
	ParentID         string `json:"parent_id"`
	TargetID         string `json:"target_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Goal             string `json:"goal"`
	Role             string `json:"role,omitempty"`
}

// AgentCoordinationItem is an authorized task and its current choices.
type AgentCoordinationItem struct {
	ID          string `json:"id"`
	ParentID    string `json:"parent_id,omitempty"`
	AssigneeID  string `json:"assignee_id,omitempty"`
	Role        string `json:"role,omitempty"`
	State       string `json:"state"`
	Goal        string `json:"goal"`
	Revision    int64  `json:"revision"`
	AcceptedSeq int64  `json:"accepted_seq"`
	Assign      bool   `json:"assign"`
	Delegate    bool   `json:"delegate"`
}

// AgentCoordinationPage holds only tasks visible to the scoped cooperator.
type AgentCoordinationPage struct {
	Items     []AgentCoordinationItem `json:"items"`
	NextAfter int64                   `json:"next_after_seq"`
	HasMore   bool                    `json:"has_more"`
}
