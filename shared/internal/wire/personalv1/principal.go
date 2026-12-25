package personalv1

// PrincipalID is the single builder of a machine's provider principal
// identity: the host id and the runtime ("codex", "claude" or "fake") joined
// by "-". Core, Orchestrator and the host derive it from the approved
// host/runtime pair; it is never taken from a caller-supplied inventory id.
func PrincipalID(hostID, executor string) string { return hostID + "-" + executor }
