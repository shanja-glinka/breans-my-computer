package wire

// Service names used as machine assertion issuers and audiences. A host
// worker's issuer is HostIssuerPrefix + host id.
const (
	ServiceCore         = "breans.core"
	ServiceMessenger    = "breans.messenger"
	ServiceOrchestrator = "breans.orchestrator"
	HostIssuerPrefix    = "breans.host."
)
