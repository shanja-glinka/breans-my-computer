package orchestration

import (
	"encoding/json"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// Payload is the prompt part of a job. It lives in the job row only until the
// job is terminal and reaches a host only inside an [Envelope].
type Payload struct {
	// WorkTurnRef identifies a Work turn for telemetry. Older jobs can omit it.
	WorkTurnRef *workbridgev1.TurnRef `json:"workTurnRef,omitempty"`
	// ComputerCooperator excludes the computer coordinator from its own help tool.
	ComputerCooperator bool   `json:"computerCooperator,omitempty"`
	Tools              string `json:"tools,omitempty"`
	SystemPrompt       string `json:"systemPrompt"`
	UserPrompt         string `json:"userPrompt"`
	// ImagePrompt is the explicit request admitted by the job's origin.
	ImagePrompt    string          `json:"imagePrompt,omitempty"`
	OutputSchema   json.RawMessage `json:"outputSchema,omitempty"`
	BehaviorDigest string          `json:"behaviorDigest,omitempty"`
	Attachments    []Attachment    `json:"attachments,omitempty"`
	TimeoutMS      int64           `json:"timeoutMs,omitempty"`
	// LogicalRevision and ProfileDigest decide whether a bound native session
	// may be resumed (UA-04). For ContextMode delta, LogicalRevision is the
	// delta base: the covered context revision the input extends, which must
	// equal the coverage of the accepted native state (PC-A05).
	LogicalRevision string `json:"logicalRevision,omitempty"`
	ProfileDigest   []byte `json:"profileDigest,omitempty"`
	// WantResume is set when the origin asked to continue a native session;
	// a turn that had to start fresh then reports continuation
	// "reconstructed" instead of a silent new session.
	WantResume bool `json:"wantResume,omitempty"`
	// ContextMode is reconstruct for a complete canonical snapshot, or delta
	// for only the input after LogicalRevision; a delta is dispatched solely
	// as a native resume of a compatible accepted state and never rebuilt.
	ContextMode string `json:"contextMode,omitempty"`
	// ContextRevisionID identifies the immutable canonical input; manifest,
	// visibility and serialized byte count are bound to provider authority.
	ContextRevisionID      string `json:"contextRevisionId,omitempty"`
	ContextManifestDigest  string `json:"contextManifestDigest,omitempty"`
	ContextVisibilityEpoch int64  `json:"contextVisibilityEpoch,omitempty"`
	ContextInputBytes      int64  `json:"contextInputBytes,omitempty"`
	// ContextTokenEstimate is nil when no compatible estimator is available.
	ContextTokenEstimate *int64 `json:"contextTokenEstimate,omitempty"`
	// WorkAttempt and WorkSkillNames are carried only for a native Work participant attempt; other origins omit them.
	WorkAttempt    *workskillv1.AttemptRef `json:"workAttempt,omitempty"`
	WorkSkillNames []string                `json:"workSkillNames,omitempty"`
	// WorkSession is the session of the task of a core_work run (IMPL-072 A1, D-148); other origins omit it, and intake refuses it for them.
	WorkSession *workbridgev1.TaskSessionRun `json:"workSession,omitempty"`
	// PersonalRole is the task-frozen personal role grant; ProviderAuthority retains its separate identity fields.
	PersonalRole *orchv1.PersonalRoleGrant `json:"personalRole,omitempty"`
	// LoopParent carries the trusted assistant input and call frozen for a Chat helper.
	LoopParent *orchv1.LoopParent `json:"loopParent,omitempty"`
	// ObserveOnly is the origin's frozen restriction on native action tools, including roleless execution.
	ObserveOnly bool `json:"observeOnly,omitempty"`
	// AllowWebSearch is the origin's frozen public-search permission for a protected Chat fallback.
	AllowWebSearch bool `json:"allowWebSearch,omitempty"`
	// NoSessionPersistence requires a fresh, ephemeral CLI for each Chat helper.
	NoSessionPersistence bool `json:"noSessionPersistence,omitempty"`
}

// Attachment is attachment metadata with a signed fetch address; bytes never
// travel in the envelope.
type Attachment struct {
	MediaID    string `json:"mediaId"`
	Status     string `json:"status"`
	Name       string `json:"name,omitempty"`
	MIME       string `json:"mime,omitempty"`
	Kind       string `json:"kind,omitempty"`
	MessageID  string `json:"messageId,omitempty"`
	Reason     string `json:"reason,omitempty"`
	FetchURL   string `json:"fetchUrl,omitempty"`
	FetchToken string `json:"fetchToken,omitempty"`
}

// EnvelopeSession identifies the exclusive native-session binding an attempt
// holds; NativeHandle is set only for a resume.
type EnvelopeSession struct {
	BindingID    string
	Generation   int64
	NativeHandle string
}

// Permit binds the envelope to the Core permit of this exact attempt and spec.
type Permit struct {
	ReservationKey string
	AttemptID      string
	SpecDigest     []byte
}

// Limits bound one turn on the host.
type Limits struct {
	TimeoutMS      int64
	MaxOutputBytes int
	MaxRSSMB       int
}

// Envelope is the DispatchEnvelope of §5.4: everything a host needs to run one
// fenced attempt. Tools declares a source-owned conversational catalog or none.
type Envelope struct {
	AttemptID     string
	JobID         string
	Fence         int64
	LeaseTTL      time.Duration
	Authority     *orch.ProviderAuthority
	SelectedRoute *orch.ProviderRoute
	// PrincipalID, CredentialVersion and HostGeneration name the exact
	// binding the attempt was reserved for (SM-A10 step 5); a host refuses
	// an envelope without them or with another version (no_send).
	PrincipalID       string
	CredentialVersion string
	HostGeneration    int64
	Executor          string
	Model             string
	Effort            string
	Mode              string
	Session           *EnvelopeSession
	Payload           Payload
	SpecDigest        []byte
	Permit            Permit
	Limits            Limits
	Tools             string
	// Trace is the W3C traceparent of the request the attempt serves (IMPL-083 F20); empty when none. The worker takes it as the
	// parent of the attempt only when it is well formed, and every receipt of the attempt carries it.
	Trace string
	// Discussion is the fenced handout of a Discussion attempt on the shared loop; nil for every other attempt.
	Discussion *DiscussionHandout
}

// Envelope modes.
const (
	ModeStart  = "start"
	ModeResume = "resume"
)

// GraphNode is one node of a fake graph submission.
type GraphNode struct {
	Key        string
	Submission orch.Submission
}

// GraphEdge is one dependency of a graph submission.
type GraphEdge struct {
	From, To string
	Policy   orch.EdgePolicy
}

// GraphSubmission is a bounded DAG accepted only from origin fake_graph.
type GraphSubmission struct {
	OriginIntentID string
	Nodes          []GraphNode
	Edges          []GraphEdge
}

// AssignRequest configures one admission pass over an allowance group.
type AssignRequest struct {
	GroupID  string
	DRR      orch.DRR
	LeaseTTL time.Duration
	HostTTL  time.Duration
	// Scheduled names the allowance groups this Orchestrator instance schedules.
	// A pinned session is judged over these groups only (D-92 item 4); empty means
	// the request's own group alone.
	Scheduled []string
}

// PermitRequest asks the product budget owner to permit exactly one attempt
// of one spec (MSA-A01 step 3).
type PermitRequest struct {
	AttemptID      string
	JobID          string
	Origin         orch.Origin
	OriginIntentID string
	SpecDigest     []byte
	ReservationKey string
	BudgetOwnerID  string
	Fence          int64
	// SessionKey is the job's session binding key (Core's logical agent
	// session), so the owner can refuse a disabled agent (AP-I01).
	SessionKey string
	// Executor and Model are the job's runtime, recorded by the owner.
	Executor, Model string
	Authority       *orch.ProviderAuthority
	SelectedRoute   *orch.ProviderRoute
}

// PermitDecision is the owner's answer; a lost answer is resolved by asking
// again for the same attempt, never by a new charge. An unreachable owner is
// an error, never a decision.
type PermitDecision string

// Permit decisions.
const (
	PermitIssued PermitDecision = "issued"
	PermitDenied PermitDecision = "denied"
)

// PermitVerdict is a decision with the owner's refusal code (e.g.
// permit_denied, quota_unavailable, agent_disabled) when denied.
type PermitVerdict struct {
	Decision PermitDecision
	Reason   string
}

// PermitOutcome is what the assigner records for a reserved attempt.
type PermitOutcome string

// Permit outcomes recorded by [PermitLedger].
const (
	OutcomeIssued  PermitOutcome = "issued"
	OutcomeDenied  PermitOutcome = "denied"
	OutcomeTimeout PermitOutcome = "timeout"
)

// Settlement reports authentic usage of one attempt to the product ledger,
// deduplicated by ReceiptKey.
type Settlement struct {
	ReceiptKey     string          `json:"receiptKey"`
	AttemptID      string          `json:"attemptId"`
	JobID          string          `json:"jobId"`
	Origin         orch.Origin     `json:"origin"`
	OriginIntentID string          `json:"originIntentId"`
	ReservationKey string          `json:"reservationKey,omitempty"`
	Executor       string          `json:"executor"`
	Model          string          `json:"model"`
	Usage          json.RawMessage `json:"usage"`
}

// HostRegistration is a host announcing its executors and principals.
// Generation increases with every boot and re-registration of the host;
// Digest fingerprints the announced inventory (SM-A10 step 4).
type HostRegistration struct {
	// SupportsVariables reports support for the computer variable registry independently of terminals and executors.
	SupportsVariables bool `json:"supportsVariables,omitempty"`
	// WorkShell is the computer-wide terminal probe result, independent of installed CLIs.
	WorkShell  bool `json:"workShell,omitempty"`
	HostID     string
	Version    string
	Generation int64
	Digest     string
	Executors  []ExecutorInfo
	Principals []PrincipalInfo
	// Program is the update status of the personal program, nil when the host reports none (IMPL-059 B15c).
	Program *ProgramStatus
}

// Binding statuses of one registration (SM-A10 step 3).
const (
	BindingAccepted  = "accepted"
	BindingRejected  = "rejected"
	BindingWithdrawn = "withdrawn"
)

// BindingResult is the per-principal answer of a registration.
type BindingResult struct {
	ID     string
	Status string
	Reason string
}

// RegistrationResult is the full per-binding outcome of one registration.
type RegistrationResult struct {
	Generation int64
	Bindings   []BindingResult
}

// Host command kinds (SM-A11/A12): the only work an Orchestrator hands a host
// besides turns. Arguments are typed; no argv, path or URL from a browser.
const (
	CommandLoginStart         = "login_start"
	CommandLoginCancel        = "login_cancel"
	CommandCredentialActivate = "credential_activate" //nolint:gosec // a command kind, not a credential
	// CommandTelegramLoginStart starts a Telegram QR login on the owner's personal computer under the login id of the owner's window
	// («Get a new code», IMPL-084 9.12); args are [TelegramLoginStartArgs].
	CommandTelegramLoginStart = "telegram_login_start"
)

// TelegramLoginStartArgs are the args of [CommandTelegramLoginStart]: the id Messenger chose for the login, 32 lowercase hex digits.
type TelegramLoginStartArgs struct {
	LoginID string `json:"login_id"`
}

// CommandProviderLoginsSet applies one owner operation to the provider logins of a personal host, or rechecks one login
// (IMPL-084 D-192); args are [ProviderLoginsArgs] and the result is [ProviderLoginsResult].
const CommandProviderLoginsSet = "provider_logins_set"

// Operations of [CommandProviderLoginsSet].
const (
	// ProviderLoginsOpApply changes the list of one executor.
	ProviderLoginsOpApply = "apply"
	// ProviderLoginsOpRecheck makes one login unchecked, so that its next turn runs one trial on it.
	ProviderLoginsOpRecheck = "recheck"
)

// ProviderLoginsArgs are the args of [CommandProviderLoginsSet]. Op is [ProviderLoginsOpApply] or [ProviderLoginsOpRecheck].
// HostGeneration is the registration generation of the computer when the command was queued (orchestrator.hosts, the generation the host
// process holds and registered with): the claim hands the command out only while the host row names it, and a host process of another
// generation refuses it. PersonalGeneration is the generation of the personal computer the window read (orchestrator.personal_workers): the
// claim hands the command out only while the personal computer is at it (IMPL-084 D-192 M7; IMPL-087 live r3: the two generations differ,
// and comparing one with the other refused every operation). OperationID identifies the operation, so a repeated delivery returns the stored
// result. The fields of an apply are ExpectedRevision, the
// list revision the window read; Order, the new priority; Disabled, the full set of disabled logins of Executor; Remove, the
// logins to delete; and AddCandidate, the candidate ID the host offered. LoginID is the login a recheck refers to.
type ProviderLoginsArgs struct {
	Op                 string   `json:"op"`
	OperationID        string   `json:"operationId"`
	HostGeneration     int64    `json:"hostGeneration"`
	PersonalGeneration int64    `json:"personalGeneration,omitempty"`
	Executor           string   `json:"executor"`
	ExpectedRevision   int64    `json:"expectedRevision"`
	Order              []string `json:"order,omitempty"`
	Disabled           []string `json:"disabled,omitempty"`
	Remove             []string `json:"remove,omitempty"`
	AddCandidate       string   `json:"addCandidate,omitempty"`
	LoginID            string   `json:"loginId,omitempty"`
}

// ProviderLoginsResult is the host's answer to [CommandProviderLoginsSet]. Outcome is one of the outcomes the domain records (applied,
// stale_revision, rejected, stale_generation, failed), or refused for a command the host could not record; Revision is the list revision after the operation.
type ProviderLoginsResult struct {
	OperationID string `json:"operationId"`
	Outcome     string `json:"outcome"`
	Revision    int64  `json:"revision"`
}

// CommandWorkEnable turns Work on for a personal host by its owner's command from the site (IMPL-119, D-221 item 6); args are
// [WorkEnableArgs]. The program records the choice as `breans work on` does and starts itself again in a safe moment.
const CommandWorkEnable = "work_enable"

// WorkEnableArgs are the args of [CommandWorkEnable]. HostGeneration is the registration generation of the computer when the command was
// queued, set by the Orchestrator: the claim hands the command out only while the host row names it, and a host process of another
// generation refuses it. AgeMs is how long ago the owner asked, by the clock of the server, at the moment the command is handed out: the
// program compares it with the age of its own choice and never the two clocks. The command carries nothing else: no path, address or
// command line.
type WorkEnableArgs struct {
	HostGeneration int64 `json:"hostGeneration"`
	AgeMs          int64 `json:"ageMs"`
}

// Host command states.
const (
	CommandQueued          = "queued"
	CommandDelivered       = "delivered"
	CommandRunning         = "running"
	CommandAwaitingUser    = "awaiting_user"
	CommandValidating      = "validating"
	CommandReadyToActivate = "ready_to_activate"
	CommandActivating      = "activating"
	CommandCompleted       = "completed"
	CommandFailed          = "failed"
	CommandCancelled       = "cancelled"
	CommandExpired         = "expired"
	CommandOutcomeUnknown  = "outcome_unknown"
)

// HostCommand is one durable control command of the Orchestrator inbox.
// Challenge holds the provider URL and one-time code of a login and is
// released only to the requesting actor; Result holds safe outcome fields.
type HostCommand struct {
	// Trace is the stored W3C traceparent of this command's input, when present.
	Trace       string
	ID          string
	HostID      string
	PrincipalID string
	Kind        string
	State       string
	RequestedBy string
	Args        json.RawMessage
	Challenge   json.RawMessage
	Result      json.RawMessage
	Reason      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ExpiresAt   time.Time
}

// HostCommandUpdate is a host's report about one command it executes.
type HostCommandUpdate struct {
	State     string
	Challenge json.RawMessage
	Result    json.RawMessage
	Reason    string
}

// CommandRequest enqueues a command; RequestKey makes it idempotent.
type CommandRequest struct {
	HostID      string
	PrincipalID string
	Kind        string
	RequestedBy string
	RequestKey  string
	Args        json.RawMessage
	TTL         time.Duration
	// OwnerScope marks a command that only an owner's own computer may take (IMPL-059 B10b): Enqueue
	// refuses it with ErrPersonalWorkerDenied unless the host is that owner's personal worker.
	OwnerScope bool
	// PressAge is how long ago the owner asked, for [CommandWorkEnable] alone.
	PressAge time.Duration
}

// ExecutorInfo is the pinned CLI of one executor on a host.
type ExecutorInfo struct {
	Executor     string          `json:"executor"`
	CLIVersion   string          `json:"cliVersion"`
	BinaryDigest string          `json:"binaryDigest"`
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
	// VerifiedVersion is the pinned CLI version the adapter was checked
	// against; a personal worker may run a newer CLIVersion of that major.
	VerifiedVersion string `json:"verifiedVersion,omitempty"`
}

// PrincipalInfo is one provider principal on a host and its allowance group.
type PrincipalInfo struct {
	// Executors are the CLIs this principal can run; a host announces the
	// principal only when one of them probed unblocked. Host side only.
	Executors         []string
	ID                string
	GroupID           string
	Provider          string
	AuthMode          string
	CredentialVersion string
}

// Group is one configured allowance group.
type Group struct {
	ID            string
	Provider      string
	Executors     []string
	AuthMode      string
	SlotCapacity  int
	PolicyVersion string
}

// RecoveryPolicy bounds one reconciler pass.
type RecoveryPolicy struct {
	UnknownTTL time.Duration
	Batch      int
}

// RecoveryStats counts what one reconciler pass changed.
type RecoveryStats struct {
	NoSend, Unknown, Reconciliation, Expired int
}

// OutboxMessage is one pending message of orch_outbox.
type OutboxMessage struct {
	ID       int64
	Topic    string
	DedupKey string
	Payload  json.RawMessage
	// TraceContext is the W3C traceparent of the request that enqueued the message (IMPL-083 phase 0); empty when none.
	TraceContext string
}

// Outbox topics.
const (
	TopicUsageSettle   = "core.usage.settle"
	TopicPermitNoSend  = "core.permit.no_send"
	TopicMessengerTask = "messenger.task.result"
	// TopicMessengerTaskStarted tells Messenger that the host really started a messenger_task turn (D-166 item 3); one per job.
	TopicMessengerTaskStarted = "messenger.task.started"
)

// TaskResult is the outcome of a messenger_task job for Messenger. State is
// completed, failed, cancelled or outcome_unknown; Reply is set only for a
// completed job whose output carries a text reply.
type TaskResult struct {
	// Model retains legacy billing identity; ReportedModel is explicit parse evidence.
	Model, ReportedModel, Channel string
	// ReadForeign comes from the host's helper receipt, never the model's answer.
	ReadForeign *bool
	// RanMS is the time of the CLI alone, from the receipt of the host; nil when the host named none.
	RanMS     *int64
	MessageID string
	TaskID    string
	JobID     string
	State     string
	Reply     string
	// GeneratedImage is the host's provider-produced JPEG, separate from model-authored output.
	GeneratedImage []byte
	// Format and Files are the v2 Messenger result fields, passed through
	// as the model returned them; Messenger validates them.
	Format string
	Files  json.RawMessage
	// Memory is the v3 "memory" list (D-157), passed through unchanged; Messenger validates it.
	Memory json.RawMessage
	// Commission is the optional v3 "commission" change of the standing commission (D-158 item 2), passed through unchanged; Messenger validates it.
	Commission json.RawMessage
	// Assignments is the "assignments" list of an assistant turn (D-187 item 3), passed through unchanged; Messenger validates it.
	Assignments json.RawMessage
	// Summary is the conversation summary of a turn asked to write one (D-164 item 2), passed through unchanged; Messenger validates it.
	Summary string
	// Expression is the "expression" object of a Messenger chat turn (D-188), passed through unchanged; Messenger validates it.
	Expression json.RawMessage
	ErrorCode  string
	Usage      json.RawMessage
	At         time.Time
}

// Diagnostics is the read-only operations projection of the Orchestrator
// (IMPL-045, SM-A04): hosts, principals, groups with occupied slots and the
// queue summary. It never calls Assign or Poll and changes nothing.
type Diagnostics struct {
	ObservedAt time.Time
	Hosts      []DiagnosticHost
	Principals []DiagnosticPrincipal
	Groups     []DiagnosticGroup
	Queue      DiagnosticQueue
}

// DiagnosticHost is one registered host with the attempts it holds.
type DiagnosticHost struct {
	ID string
	// Kind is main or shared: the read lists only live workers of those kinds.
	Kind            string
	Version         string
	State           string
	LastSeenAt      time.Time
	RegisteredAt    time.Time
	Executors       []ExecutorInfo
	ActiveAttempts  int
	UnknownAttempts int
	// Personal marks a registered owner's machine; it never serves other users.
	Personal bool
}

// DiagnosticPrincipal is one account binding as registered.
type DiagnosticPrincipal struct {
	ID, GroupID, HostID, Provider, AuthMode, CredentialVersion, State string
}

// DiagnosticWindow is the current allowance window of a group.
type DiagnosticWindow struct {
	Kind, Coverage           string
	StartsAt, EndsAt         time.Time
	CapacityUnits            *int64
	ReservedUnits, UsedUnits int64
}

// DiagnosticGroup is a group with its occupied slots; unknown attempts are counted as occupied.
type DiagnosticGroup struct {
	ID, Provider, AuthMode, State, PolicyVersion string
	SlotCapacity, Occupied, Unknown              int
	Window                                       *DiagnosticWindow
}

// DiagnosticQueue counts jobs by state; OldestSeconds is nil without queued work.
type DiagnosticQueue struct {
	Queued, WaitingCapacity, Running, Unknown int
	OldestSeconds                             *float64
}
