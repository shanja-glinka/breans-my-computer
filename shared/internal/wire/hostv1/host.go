package hostv1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// Routes served by Orchestrator. Formats take the host or attempt id.
const (
	RegisterPath          = wire.MachinePathPrefix + "hosts:register"
	PollPathFormat        = wire.MachinePathPrefix + "hosts/%s/assignments:poll"
	HeartbeatPathFormat   = wire.MachinePathPrefix + "attempts/%s:heartbeat"
	DispatchingPathFormat = wire.MachinePathPrefix + "attempts/%s:dispatching"
	ReceiptsPathFormat    = wire.MachinePathPrefix + "attempts/%s/receipts"
	// RouteClass is the assertion route of host calls.
	RouteClass = "host"
)

// PollPath returns the poll route of a host.
func PollPath(hostID string) string { return fmt.Sprintf(PollPathFormat, hostID) }

// HeartbeatPath returns the heartbeat route of an attempt.
func HeartbeatPath(attemptID string) string { return fmt.Sprintf(HeartbeatPathFormat, attemptID) }

// DispatchingPath returns the dispatching route of an attempt.
func DispatchingPath(attemptID string) string { return fmt.Sprintf(DispatchingPathFormat, attemptID) }

// ReceiptsPath returns the receipts route of an attempt.
func ReceiptsPath(attemptID string) string { return fmt.Sprintf(ReceiptsPathFormat, attemptID) }

// Receipt kinds.
const (
	ReceiptPrepared    = "prepared"
	ReceiptDispatching = "dispatching"
	ReceiptDelivered   = "delivered"
	ReceiptProgress    = "progress"
	ReceiptUsage       = "usage"
	ReceiptResult      = "result"
	ReceiptError       = "error"
	ReceiptCancelled   = "cancelled"
	ReceiptNoSend      = "no_send"
)

// Session modes.
const (
	ModeStart  = "start"
	ModeResume = "resume"
)

// ToolsNone disables product tools for nonconversational origins.
const ToolsNone = "none"

// Executor describes one CLI available on a host.
type Executor struct {
	Executor     string   `json:"executor"`
	CLIVersion   string   `json:"cliVersion"`
	BinaryDigest string   `json:"binaryDigest"`
	Capabilities []string `json:"capabilities"`
	// VerifiedVersion is the adapter's pinned CLI version (IMPL-050).
	VerifiedVersion string `json:"verifiedVersion,omitempty"`
}

// Principal is a provider identity on a host; secrets never travel.
type Principal struct {
	ID                string `json:"id"`
	Provider          string `json:"provider"`
	AuthMode          string `json:"authMode"`
	CredentialVersion string `json:"credentialVersion"`
}

// RegisterRequest announces a host and its capabilities. Generation grows
// with every boot and re-registration; Digest fingerprints the inventory.
type RegisterRequest struct {
	// SupportsVariables reports support for the computer variable registry independently of terminals and executors.
	SupportsVariables bool `json:"supportsVariables,omitempty"`
	// WorkShell is the computer-wide terminal probe result, independent of installed CLIs.
	WorkShell bool `json:"workShell,omitempty"`
	wire.Header
	HostID     string      `json:"hostId"`
	Version    string      `json:"version"`
	Generation int64       `json:"generation"`
	Digest     string      `json:"digest"`
	Executors  []Executor  `json:"executors"`
	Principals []Principal `json:"principals"`
	// Program is the update status of the personal program (IMPL-059 B15c); omitted when the host reports none.
	Program *ProgramStatus `json:"program,omitempty"`
}

// ProgramStatus is the update status of the personal program: state (current, pending, deferred, disabled or failed),
// a reason from a closed list, and when the state last changed (IMPL-059 B15c).
type ProgramStatus struct {
	// CLI reports the managed copy or a bounded PATH fallback reason for each executor (D-152).
	// Desktop carries the managed tool and actual capability checks independently of CLI readiness.
	Desktop *personalv1.DesktopState `json:"desktop,omitempty"`
	CLI     []wire.CLICopyStatus     `json:"cli,omitempty"`
	// Providers are the reasons the host gives for executors it does not announce (IMPL-077 G11); an Orchestrator that
	// predates the field ignores it.
	// It is raw on purpose: a receiver decodes it apart ([wire.DecodeProviderIssues]) and drops it alone when its form is
	// wrong, so a bad value never costs the registration or the poll the rest of its report.
	Providers json.RawMessage `json:"providers,omitempty"`
	// Logins are the provider logins of the program (IMPL-084 D-192); an Orchestrator that predates the field ignores it. It is
	// raw for the same reason as Providers: the receiver decodes it apart ([wire.DecodeProviderLogins]) and drops it alone.
	Logins json.RawMessage `json:"logins,omitempty"`
	State  string          `json:"state"`
	Reason string          `json:"reason,omitempty"`
	Since  time.Time       `json:"since"`
}

// PollRequest is the body of the host poll; it carries the update status of the personal program on every poll
// (IMPL-059 B15c). An Orchestrator that predates the field ignores it.
type PollRequest struct {
	wire.Header
	Program *ProgramStatus `json:"program,omitempty"`
	// TurnUnits is the listing of the live turn units of the root launcher (IMPL-060, IMPL-084 phase 4-O6). A host sends it only after it has the
	// listEpoch of a poll answer; it is omitted when the listing failed or the turns do not run through the launcher.
	TurnUnits *TurnListing `json:"turnUnits,omitempty"`
	// HostGeneration is the registration generation the sending process holds (IMPL-083 phase 5 FIN-ORCH-05). A host that runs Discussion
	// turns sends it with every poll, so that the Orchestrator hands a Discussion turn and settles attempts only for the process the row
	// of the host names now, not for an older process of the same host. Omitted by a host that predates the field.
	HostGeneration int64 `json:"hostGeneration,omitempty"`
}

// TurnListing is the listing of the live turn units that a poll carries (IMPL-084 phase 4-O6). Epoch is the listEpoch of the poll answer that the
// listing started after; Live counts the turn units the launcher still runs, and Units names them as threads-turn-<turn>. An Orchestrator that
// predates the field ignores it.
type TurnListing struct {
	Epoch time.Time `json:"epoch"`
	Live  int       `json:"live"`
	Units []string  `json:"units"`
}

// Binding is the per-principal answer of a registration: accepted,
// rejected (with a reason) or withdrawn.
type Binding struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Command routes and DTOs of the host control inbox (SM-A11/A12).
const (
	CommandsPollPathFormat  = wire.MachinePathPrefix + "hosts/%s/commands:poll"
	CommandUpdatePathFormat = wire.MachinePathPrefix + "commands/%s:update"
)

// PrincipalsCheckPathFormat is the host route that reports the login and limits of its own
// principals (IMPL-059 B12); the body is a [PrincipalsCheckRequest].
const PrincipalsCheckPathFormat = wire.MachinePathPrefix + "hosts/%s/principals:check"

// PrincipalsCheckPath returns the principal check route of a host.
func PrincipalsCheckPath(hostID string) string { return fmt.Sprintf(PrincipalsCheckPathFormat, hostID) }

// CommandsPollPath returns the command poll route of a host.
func CommandsPollPath(hostID string) string { return fmt.Sprintf(CommandsPollPathFormat, hostID) }

// CommandUpdatePath returns the update route of a command.
func CommandUpdatePath(id string) string { return fmt.Sprintf(CommandUpdatePathFormat, id) }

// Command is one control command delivered to a host.
type Command struct {
	// Trace is the W3C traceparent of the request the command serves (IMPL-083 phase 0); empty when none. The host carries it into
	// its own context; the server never takes a host's echo of it as a parent.
	Trace       string          `json:"trace,omitempty"`
	RequestedBy string          `json:"requestedBy"`
	ID          string          `json:"id"`
	PrincipalID string          `json:"principalId,omitempty"`
	Kind        string          `json:"kind"`
	State       string          `json:"state"`
	Args        json.RawMessage `json:"args"`
	ExpiresAt   time.Time       `json:"expiresAt"`
}

// CommandsResponse lists the commands claimed by one poll.
type CommandsResponse struct {
	wire.Header
	// ListEpoch is the database time at which the Orchestrator built this answer (IMPL-084 phase 4-O6); the host lists its turn units after it.
	ListEpoch *time.Time `json:"listEpoch,omitempty"`
	Commands  []Command  `json:"commands"`
}

// CommandUpdateRequest reports the progress of a command.
type CommandUpdateRequest struct {
	wire.Header
	State     string          `json:"state"`
	Challenge json.RawMessage `json:"challenge,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Reason    string          `json:"reason,omitempty"`
}

// RegisterResponse tells the host its lease and poll parameters.
type RegisterResponse struct {
	wire.Header
	LeaseTTLMs    int64     `json:"leaseTtlMs"`
	PollTimeoutMs int64     `json:"pollTimeoutMs"`
	Generation    int64     `json:"generation"`
	Bindings      []Binding `json:"bindings"`
}

// Session is the native session binding of an attempt.
type Session struct {
	BindingID    string `json:"bindingId,omitempty"`
	Generation   int64  `json:"generation"`
	NativeHandle string `json:"nativeHandle,omitempty"`
}

// Instructions carry the private system prompt of the behavior snapshot.
type Instructions struct {
	SystemPrompt   string `json:"systemPrompt"`
	BehaviorDigest string `json:"behaviorDigest"`
}

// Input is the user prompt and expected output schema.
type Input struct {
	ContextRevisionID      string          `json:"contextRevisionId,omitempty"`
	ContextManifestDigest  string          `json:"contextManifestDigest,omitempty"`
	ContextVisibilityEpoch int64           `json:"contextVisibilityEpoch,omitempty"`
	ContextInputBytes      int64           `json:"contextInputBytes,omitempty"`
	ContextTokenEstimate   *int64          `json:"contextTokenEstimate,omitempty"`
	UserPrompt             string          `json:"userPrompt"`
	OutputSchema           json.RawMessage `json:"outputSchema,omitempty"`
}

// Attachment is a signed fetch of one confirmed media.
type Attachment struct {
	MediaID    string `json:"mediaId"`
	Status     string `json:"status"`
	FetchURL   string `json:"fetchUrl"`
	FetchToken string `json:"fetchToken"`
	Name       string `json:"name,omitempty"`
	MIME       string `json:"mime,omitempty"`
	Kind       string `json:"kind,omitempty"`
	MessageID  string `json:"messageId,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// PermitRef binds the envelope to Core's product permit.
type PermitRef struct {
	ReservationKey string `json:"reservationKey"`
	AttemptID      string `json:"attemptId"`
	SpecDigest     string `json:"specDigest"`
}

// Limits bound one execution on the host.
type Limits struct {
	TimeoutMs      int64 `json:"timeoutMs"`
	MaxOutputBytes int64 `json:"maxOutputBytes"`
	MaxRSSMb       int64 `json:"maxRssMb"`
}

// DispatchEnvelope is the only package a host executes (07 §3). Before
// spawn the host verifies the fence, the permit digest and the pinned CLI
// binary digest; otherwise it sends a no_send receipt.
type DispatchEnvelope struct {
	// ListEpoch is the database time at which the Orchestrator built this answer (IMPL-084 phase 4-O6); the host lists its turn units after it.
	ListEpoch *time.Time `json:"listEpoch,omitempty"`
	// WorkTurnRef identifies a Work turn for telemetry. Older jobs can omit it.
	WorkTurnRef *workbridgev1.TurnRef `json:"workTurnRef,omitempty"`
	// Trace is the W3C traceparent of the turn (IMPL-083 phase 0); empty when none.
	Trace string `json:"trace,omitempty"`
	wire.Header
	Authority     *wire.ProviderAuthority `json:"providerAuthority,omitempty"`
	SelectedRoute *wire.ProviderRoute     `json:"selectedRoute,omitempty"`
	ContextMode   string                  `json:"contextMode,omitempty"`
	AttemptID     string                  `json:"attemptId"`
	JobID         string                  `json:"jobId"`
	Fence         int64                   `json:"fence"`
	LeaseTTLMs    int64                   `json:"leaseTtlMs"`
	// PrincipalID, CredentialVersion and HostGeneration name the exact
	// binding of the reservation (SM-A10 step 5); a host without them
	// refuses the envelope as no_send instead of picking an executor.
	PrincipalID       string       `json:"principalId"`
	CredentialVersion string       `json:"credentialVersion"`
	HostGeneration    int64        `json:"hostGeneration"`
	Executor          string       `json:"executor"`
	Model             string       `json:"model"`
	Effort            string       `json:"effort"`
	Mode              string       `json:"mode"`
	Session           Session      `json:"session"`
	Instructions      Instructions `json:"instructions"`
	Input             Input        `json:"input"`
	Attachments       []Attachment `json:"attachments"`
	Permit            PermitRef    `json:"permit"`
	Limits            Limits       `json:"limits"`
	Tools             string       `json:"tools"`
	// PersonalRole is the current accepted Messenger task's frozen grant, delivered only in its personal-host envelope.
	PersonalRole *orchv1.PersonalRoleGrant `json:"personalRole,omitempty"`
	// LoopParent identifies the trusted parent input and call of a Chat helper.
	LoopParent *orchv1.LoopParent `json:"loopParent,omitempty"`
	// ObserveOnly is the signed origin restriction on native action tools, independent of the personal role.
	ObserveOnly bool `json:"observeOnly,omitempty"`
	// AllowWebSearch is the signed origin's public-search permission for a protected Chat fallback.
	AllowWebSearch bool `json:"allowWebSearch,omitempty"`
	// NoSessionPersistence is required for every Chat helper and prohibits native resume.
	NoSessionPersistence bool `json:"noSessionPersistence,omitempty"`
	// WorkAttempt and WorkSkillNames are the app-admitted participant skill ref and exact selected catalog.
	WorkAttempt    *workskillv1.AttemptRef `json:"workAttempt,omitempty"`
	WorkSkillNames []string                `json:"workSkillNames,omitempty"`
	// WorkSession is the session of the task of a core_work run (IMPL-072 A1, D-148): the host goes on in its native session only when its
	// passport matches, and reports the continuation either way.
	WorkSession *workbridgev1.TaskSessionRun `json:"workSession,omitempty"`
	// ContinueRequested is set when the origin asked to continue a native
	// session; with Mode start the host reports continuation "reconstructed".
	ContinueRequested bool `json:"continueRequested,omitempty"`
	// Discussion is the fenced handout of a Discussion attempt on the shared loop (IMPL-083 phase 5); absent for every other attempt, so a host
	// that predates it ignores the member.
	Discussion *DiscussionHandout `json:"discussion,omitempty"`
}

// DiscussionHandout is the fenced handout of a Discussion attempt: the fence the host runs the attempt under and the grant template of its
// one candidate. The host completes the grant with the Orchestrator as issuer and audience and with the argument digest of the body.
type DiscussionHandout struct {
	Fence orchv1.Fence   `json:"fence"`
	Grant CandidateGrant `json:"grant"`
	// Execution is the execution identity of the attempt (run, attempt, route, round, product attempt, frozen revision and deadline); the
	// candidate echoes it exactly, and the Orchestrator refuses any other.
	Execution discussionv1.Execution `json:"execution"`
}

// CandidateGrant is the grant template of the candidate of a Discussion attempt, without the argument digest of the candidate body.
type CandidateGrant struct {
	GrantID   string    `json:"grantId"`
	ActionKey string    `json:"actionKey"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// FenceRequest carries the attempt fence of heartbeat and dispatching, and the traceparent of their call.
type FenceRequest struct {
	wire.Header
	Fence int64 `json:"fence"`
	// Trace is the W3C traceparent of the call (IMPL-084 phase 4-F20); the Orchestrator continues the request span from it. Absent when none is known.
	Trace string `json:"trace,omitempty"`
}

// HeartbeatRequest is the heartbeat body.
type HeartbeatRequest = FenceRequest

// DispatchingRequest is the mandatory ack before spawning the CLI; without
// it the attempt is provably not sent.
type DispatchingRequest = FenceRequest

// HeartbeatResponse extends the lease; Cancel asks the host to stop. A
// stale fence answers 409 stale_fence and the host must stop working.
type HeartbeatResponse struct {
	wire.Header
	LeaseExpiresAt time.Time `json:"leaseExpiresAt"`
	Cancel         bool      `json:"cancel"`
}

// Receipt is one idempotent report keyed by (attempt, Kind, Seq).
type Receipt struct {
	Seq   int    `json:"seq"`
	Kind  string `json:"kind"`
	Fence int64  `json:"fence"`
	// Body carries the payload selected by Kind, including ComputerEffectEvidence for ReceiptComputerEffect.
	Body json.RawMessage `json:"body,omitempty"`
	// Trace is the W3C traceparent of the attempt's request (IMPL-083 F20); absent from an older host and when none is known.
	Trace string `json:"trace,omitempty"`
}

// ReceiptComputerEffect selects a late host report of a Telegram effect.
const ReceiptComputerEffect = "computer_effect"

// ComputerEffectEvidence decodes a typed late receipt without accepting a relay
// revision or new effect fence in place of its original attempt identity.
func (r Receipt) ComputerEffectEvidence() (orchv1.ComputerEffectEvidence, error) {
	var evidence orchv1.ComputerEffectEvidence
	if r.Kind != ReceiptComputerEffect || r.Seq < 1 || r.Fence < 1 || !json.Valid(r.Body) {
		return evidence, orchv1.ErrInvalidComputerEffect
	}
	decoder := json.NewDecoder(bytes.NewReader(r.Body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&evidence); err != nil {
		return evidence, err
	}
	return evidence, evidence.Validate()
}

// ReceiptsRequest sends a batch of receipts of one attempt.
type ReceiptsRequest struct {
	wire.Header
	Receipts []Receipt `json:"receipts"`
}

// ReceiptsResponse reports how many receipts were applied under the
// current fence; stale ones are stored with applied=false.
type ReceiptsResponse struct {
	wire.Header
	Applied int  `json:"applied"`
	Stale   int  `json:"stale"`
	Cancel  bool `json:"cancel"`
}
