package workbridgev1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire"

// Creation routes of IMPL-067 B5: the host polls the work creations Core asked of its computer and reports a
// failed one. The success of a creation is the registration with RegisterBody.CreationAttempt, so there is
// no acknowledgement route. The host side is formatted with the signed host id; Orchestrator forwards each
// call to the matching Core route with the Authority it built from the verified personal worker.
const (
	HostCreationsPathFormat    = wire.MachinePathPrefix + "hosts/%s/work:creations"
	HostCreationFailPathFormat = wire.MachinePathPrefix + "hosts/%s/work:creations:fail"

	CreationsPath    = wire.MachinePathPrefix + "work:creations"
	CreationFailPath = wire.MachinePathPrefix + "work:creations:fail"
)

// MaxCreationsPerPoll bounds the creations one poll returns.
const MaxCreationsPerPoll = 8

// Codes of the creation routes beyond the shared wire codes.
const (
	// CodeCreationClosed: the creation attempt of the registration is not pending, has expired, or belongs to
	// another host or assembly revision; the local core marks its local work abandoned.
	CodeCreationClosed wire.Code = "creation_closed"
	// CodeCreationRequired: the work has creation attempts and no registration, and the registration named none.
	CodeCreationRequired wire.Code = "creation_required"
	// CodeAgentArchived: the registration adds an archived or deleted agent to a work (D-149): a new work, or a new revision of a
	// running work that brings the agent in or moves it to another behaviour version. A member the work already runs stays.
	CodeAgentArchived wire.Code = "agent_archived"
)

// Failure codes a host reports in CreationFailBody.Code. The set is open: any bounded code is accepted.
const (
	// CreationFailAssembly: the local work could not be built from the assembly revision.
	CreationFailAssembly = "assembly_failed"
	// CreationFailCapabilityMissing: the computer lacks a capability a role of the assembly needs.
	CreationFailCapabilityMissing = "capability_missing"
	// CreationFailProviderLogin: the computer has a login for none of the providers the assembly needs. A login for some of
	// them builds the work, and the runs of the others wait (ReasonProviderUnavailable, IMPL-067 F-023).
	CreationFailProviderLogin = "provider_login_missing"
	// CreationFailCooperatorExecutor: the owner chose a cooperator model of an executor the computer cannot run (it is not among
	// its approved executors with an activated login). Core itself closes the attempt with it when it hands the attempt to the host.
	CreationFailCooperatorExecutor = "cooperator_executor_unavailable"
	// CreationFailWorkspaceRequired: the assembly needs a work folder the owner has not chosen locally.
	CreationFailWorkspaceRequired = "workspace_required"
	// CreationFailContinuation: the note the owner asked to continue could not be read in the folder of the work, or it fails the checks of
	// reading (IMPL-071 Z7). Nothing is built.
	CreationFailContinuation = "continuation_note_unavailable"
)

// CreationsBody asks for the pending creations of the signing host, at most Limit (up to MaxCreationsPerPoll).
type CreationsBody struct {
	Limit int `json:"limit"`
}

// HostCreationsRequest is the host request of HostCreationsPathFormat.
type HostCreationsRequest struct {
	wire.Header
	CreationsBody
}

// CreationsRequest is the forwarded request of CreationsPath.
type CreationsRequest struct {
	wire.Header
	Authority Authority     `json:"authority"`
	Body      CreationsBody `json:"body"`
}

// Creation is one pending creation attempt of the host. The attempt is leased until LeaseUntil (RFC 3339
// UTC) and handed out again after it, so a host may see the same attempt more than once. ContainerID is the
// id Core gave the work; the registration of the attempt uses it.
type Creation struct {
	WorkID             string `json:"workId"`
	Attempt            int64  `json:"attempt"`
	AssemblyRevisionID string `json:"assemblyRevisionId"`
	ContainerID        string `json:"containerId"`
	LeaseUntil         string `json:"leaseUntil"`
	// OwnerID is the owner of the work, filled by Core from the creation row. The host names the local work's owner by
	// it; an answer of a Core that predates it leaves it empty.
	OwnerID string `json:"ownerId,omitempty"`
	// CapabilitiesKnown tells that Capabilities is Core's reading of what this computer announced to Orchestrator at its
	// last registration (the verified report, never a host's own claim). False means Core could not read it: the host then
	// neither passes nor fails a capability check, and waits for the next lease. Capabilities may be empty when known.
	CapabilitiesKnown bool     `json:"capabilitiesKnown,omitempty"`
	Capabilities      []string `json:"capabilities,omitempty"`
	// LoginKnown tells that RequiredProviders and LoggedInProviders are Core's reading: providers = executor names; an
	// executor counts as logged in when a principal of the computer with an activated login serves it, by the executors of
	// the principal's allowance group at Orchestrator. They are the providers the roles of the assembly revision need,
	// and those among them for which this computer has an activated login (D-78, D-92 item 9), from the verified state
	// at Orchestrator, never from a host's claim. False means Core could not read it: the host
	// then waits for the next lease instead of passing or failing. Required providers none of which is logged in are the
	// creation failure CreationFailProviderLogin; a mixed team with a login for some of them is built (IMPL-067 F-023).
	LoginKnown        bool     `json:"loginKnown,omitempty"`
	RequiredProviders []string `json:"requiredProviders,omitempty"`
	LoggedInProviders []string `json:"loggedInProviders,omitempty"`
	// Cooperation is the switch "Cooperation" the work was created with, as Core froze it in the attempt (IMPL-067 10G-S,
	// V3). False tells the host to build the work with no service participants, whatever the assembly answer lists. Absent
	// (a Core that predates it) is the previous behaviour: the assembly answer decides.
	Cooperation *bool `json:"cooperation,omitempty"`
	// ContinueFromWorkID is the work whose note in the folder of this work the owner asked to continue (IMPL-071 Z7); empty for an ordinary
	// creation. Only a computer that announced CapabilityWorkNoteV1 is handed an attempt that carries it.
	ContinueFromWorkID string `json:"continueFromWorkId,omitempty"`
	// ProjectFolder is the folder the computer prepares before it builds the work (D-224 item 3); absent leaves the folder to the owner's
	// choice. Only a computer that announced CapabilityWorkProjectFolderV1 is handed an attempt that carries it.
	ProjectFolder *ProjectFolder `json:"projectFolder,omitempty"`
	// WantStack asks a capable computer to include the stack with its prepared folder answer.
	WantStack bool `json:"wantStack,omitempty"`
}

// CreationsResponse lists the pending creations of the host.
type CreationsResponse struct {
	wire.Header
	Creations []Creation `json:"creations"`
}

// CreationFailBody reports that the attempt cannot succeed on this host; Code is at most MaxReasonBytes.
type CreationFailBody struct {
	WorkID  string `json:"workId"`
	Attempt int64  `json:"attempt"`
	Code    string `json:"code"`
}

// HostCreationFailRequest is the host request of HostCreationFailPathFormat.
type HostCreationFailRequest struct {
	wire.Header
	CreationFailBody
}

// CreationFailRequest is the forwarded request of CreationFailPath.
type CreationFailRequest struct {
	wire.Header
	Authority Authority        `json:"authority"`
	Body      CreationFailBody `json:"body"`
}

// CreationFailResponse acknowledges a failure report; State is the state of the attempt afterwards.
type CreationFailResponse struct {
	wire.Header
	WorkID  string `json:"workId"`
	Attempt int64  `json:"attempt"`
	State   string `json:"state"`
}
