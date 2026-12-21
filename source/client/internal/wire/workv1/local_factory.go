package workv1

const (
	// OpAgentCreateLocal defines a local agent under an explicit creation grant.
	OpAgentCreateLocal = "agent_create_local"
	// OpAgentCreateWork creates a local Work containing agents from the same grant.
	OpAgentCreateWork = "agent_create_work"
	// OpAgentInvite adds an existing factory-defined member to a local Work.
	OpAgentInvite = "agent_invite"
	// OpAgentOwnProfile reads one authenticated local factory definition.
	OpAgentOwnProfile = "agent_own_profile"
	// CodeFactoryLimit reports a consumed owner-granted local creation or invitation budget.
	CodeFactoryLimit = "local_factory_limit"
)

// AgentCreateLocalPayload names the visible label and instructions of a new
// local agent.
type AgentCreateLocalPayload struct {
	Secret       string `json:"secret"`
	Name         string `json:"name"`
	Instructions string `json:"instructions,omitempty"`
}

// AgentCreateWorkPayload names agents created by the requesting factory scope.
type AgentCreateWorkPayload struct {
	Secret         string   `json:"secret"`
	AgentIDs       []string `json:"agent_ids"`
	Representative string   `json:"representative_agent_id"`
}

// AgentInvitePayload adds one definition to the creator's own Work at the expected revision.
type AgentInvitePayload struct {
	Secret           string `json:"secret"`
	WorkID           string `json:"target_work_id"`
	AgentID          string `json:"agent_id"`
	ExpectedRevision string `json:"expected_config_revision"`
}

// AgentCreation is the receipt for a local definition, Work or roster change.
type AgentCreation struct {
	ID             string `json:"id"`
	ConfigRevision string `json:"config_revision,omitempty"`
	Replayed       bool   `json:"replayed"`
}

// AgentOwnProfilePayload authenticates the fixed Work actor without a profile selector.
type AgentOwnProfilePayload struct {
	Secret string `json:"secret"`
}

// AgentOwnProfile contains the caller's own agent definition.
type AgentOwnProfile struct {
	AgentID      string `json:"agent_id"`
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}
