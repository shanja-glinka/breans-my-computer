package workbridgev1

// OpNativeDelegate delivers an owner-granted native agent's exact delegation.
const OpNativeDelegate = "native_delegate"

// CapabilityWorkNativeCoordinationV1 identifies a Work core that validates a leased native delegation.
const CapabilityWorkNativeCoordinationV1 = "work_native_coordination_v1"

// NativeDelegateArgs are Core-frozen identities and the signed revision and goal.
type NativeDelegateArgs struct {
	Revision         string `json:"revision"`
	ParentItemID     string `json:"parentItemId"`
	ExpectedRevision int64  `json:"expectedRevision"`
	ActorID          string `json:"actorId"`
	ActorAgentID     string `json:"actorAgentId"`
	ActorRole        string `json:"actorRole"`
	TargetID         string `json:"targetId"`
	TargetAgentID    string `json:"targetAgentId"`
	TargetRole       string `json:"targetRole"`
	Goal             string `json:"goal"`
}
