// Package workbridgev1 defines the bridge between the owner's local Work core
// and Core (IMPL-067 B3): the host sends register, submit, status and cancel to
// Orchestrator under its host proof; Orchestrator adds the authority it built
// from the verified personal worker and forwards the request to Core. A host
// body never carries an owner, a host, a payer, a permit or a route.
package workbridgev1

import (
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// Host routes (workcore → Orchestrator), formatted with the signed host id.
const (
	HostRegisterPathFormat = wire.MachinePathPrefix + "hosts/%s/work:register"
	HostSubmitPathFormat   = wire.MachinePathPrefix + "hosts/%s/work:submit"
	HostStatusPathFormat   = wire.MachinePathPrefix + "hosts/%s/work:status"
	HostCancelPathFormat   = wire.MachinePathPrefix + "hosts/%s/work:cancel"
)

// Core routes (Orchestrator → Core); only the Orchestrator issuer may call them.
const (
	RegisterPath = wire.MachinePathPrefix + "work:register"
	SubmitPath   = wire.MachinePathPrefix + "work:submit"
	StatusPath   = wire.MachinePathPrefix + "work:status"
	CancelPath   = wire.MachinePathPrefix + "work:cancel"
	// RouteClass is the service-pair route class of the Core routes.
	RouteClass = "work-bridge"
)

// Bounds of the host bodies.
const (
	MaxIDBytes = 128
	// MaxRevisionBytes bounds the opaque configuration revision of the local core.
	MaxRevisionBytes    = 128
	MaxParticipants     = 16
	MaxInstructionBytes = 64 << 10
	MaxReasonBytes      = 256
)

// Participant is one agent participant of a work's composition.
type Participant struct {
	ParticipantID string `json:"participantId"`
	AgentID       string `json:"agentId"`
}

// Composition is the registered composition of one configuration revision.
// The representative is always the owner, so it is not sent.
type Composition struct {
	Participants []Participant `json:"participants"`
}

// RegisterBody is what the host sends to register a work revision. The
// revision is the opaque configuration revision of the local core; Core keeps
// its own ordinal of each new revision of a work for the funding scope.
type RegisterBody struct {
	WorkID         string      `json:"workId"`
	ConfigRevision string      `json:"configRevision"`
	Composition    Composition `json:"composition"`
	// Rebind is the owner's explicit move of the work to the signing host (IMPL-067 B3b R3); without it a
	// registration from another host answers CodeBoundElsewhere.
	Rebind bool `json:"rebind,omitempty"`
	// WorkspaceMode is the work folder mode of this work on the signing host (IMPL-067 B4, D-113): none, read or
	// write. The folder path never leaves the computer.
	WorkspaceMode string `json:"workspaceMode,omitempty"`
	// CreationAttempt links the registration to the creation attempt of the work (IMPL-067 B5): the host
	// polled the attempt, built the local work and registers it as the success of the attempt. Zero for a
	// work with no creation (a local CLI work, a re-registration); omitted then, so an old body is unchanged.
	CreationAttempt int64 `json:"creationAttempt,omitempty"`
	// PolicyChange explicitly creates a policy-only registration from the expected previous revision.
	PolicyChange *ServicePolicyChange `json:"policyChange,omitempty"`
	// RouteVersion opts in to Core-issued Bridge grants after capability negotiation.
	RouteVersion int `json:"routeVersion,omitempty"`
}

// Validate checks the registration's optional route-grant negotiation.
func (b RegisterBody) Validate() error {
	if b.RouteVersion != 0 && b.RouteVersion != workleasev1.RouteGrantVersion {
		return workleasev1.ErrInvalid
	}
	return nil
}

// SubmitBody is what the host sends to start one attempt.
type SubmitBody struct {
	// Development requests the Development action format for this frozen attempt.
	// Core verifies the registered assembly and chooses the contract for its pinned role.
	Development bool `json:"development,omitempty"`
	// ProjectRead asks for read-only access to the project copy on the cooperator's own task.
	ProjectRead        bool   `json:"projectRead,omitempty"`
	ExecutionRequestID string `json:"executionRequestId"`
	WorkID             string `json:"workId"`
	ConfigRevision     string `json:"configRevision"`
	ItemID             string `json:"itemId"`
	Attempt            int64  `json:"attempt"`
	Generation         int64  `json:"generation"`
	ParticipantID      string `json:"participantId"`
	Instruction        string `json:"instruction"`
	// Role is the work role of the item (IMPL-067 B4); empty for works registered before B4.
	Role string `json:"role,omitempty"`
	// Context is the data layer (d) the local core assembled for this attempt, frozen with the attempt (B4 N3):
	// at most MaxContextBytes; Core places it only in the data layer.
	Context string `json:"context,omitempty"`
	// Schema reports whether the run expects the structured action output (B4 N1).
	Schema bool `json:"schema,omitempty"`
	// SchemaKind is the version of that schema (SchemaV1, SchemaV2), frozen with the attempt (IMPL-067 10B, K83).
	// Empty is v1, so a host that predates the field and a Core that predates it agree. A Core that does not know a
	// kind refuses the submit as invalid_request.
	SchemaKind string `json:"schemaKind,omitempty"`
	// Session is the session of the task the attempt runs in (IMPL-072 A1, D-148), sent only for a work whose Core announced
	// work_task_session_v1; nil otherwise, so a submit of before encodes as it did.
	Session *TaskSession `json:"session,omitempty"`
	// RouteVersion and RouteGrant identify the negotiated routed Bridge lane.
	RouteVersion int                     `json:"routeVersion,omitempty"`
	RouteGrant   *workleasev1.RouteGrant `json:"routeGrant,omitempty"`
}

// ValidateRoute rejects ungranted routed keys and binds granted keys to the
// Work, lane, epoch and issued counter range. Core also authenticates the
// proof and compares its scope to the current durable registration.
func (b SubmitBody) ValidateRoute() error {
	if b.RouteVersion == 0 && b.RouteGrant == nil && !workleasev1.RoutedExecutionID(b.ExecutionRequestID) {
		return nil
	}
	g := b.RouteGrant
	if b.RouteVersion != workleasev1.RouteGrantVersion || g == nil || g.Route != workleasev1.RouteBridge ||
		g.Scope.WorkID != b.WorkID || !g.Contains(b.ExecutionRequestID) {
		return workleasev1.ErrInvalid
	}
	return nil
}

func (b SubmitBody) validate() error {
	if b.Attempt < 1 || b.Generation < 1 || b.Instruction == "" || len(b.Instruction) > MaxInstructionBytes ||
		len(b.Context) > MaxContextBytes || (b.Session != nil && (!b.Schema || !b.Session.Valid())) {
		return workleasev1.ErrInvalid
	}
	return b.ValidateRoute()
}

// TaskSession names the session of a task: Key the session, ResumeAfter the execution request of the accepted turn the attempt may go on after
// (empty for the first turn of the session), and Delta what a resumed turn reads instead of the whole data layer. The computer goes on in the
// native session only when its own passport of the session says that very turn wrote it last; otherwise the turn starts from Context.
type TaskSession struct {
	Key         string `json:"key"`
	ResumeAfter string `json:"resumeAfter,omitempty"`
	Delta       string `json:"delta,omitempty"`
}

// TaskSessionRun is the session of a task as Core freezes it with a Work run and the computer reads it (IMPL-072 A1, D-148): the key and the resume
// point the work core named, the prompt a resumed turn is sent instead of the whole input (the delta and the task), and the fingerprint of everything
// Core fixed for the turn besides its data (executor, model, effort, behaviour, grant, catalogue, schema and the layers above the data). The computer
// goes on in the native session only when its passport of the session names the same fingerprint and the same accepted turn. The system prompt of
// every turn of a session is the layers above the data, and the Work data is a user message (the whole data in the first message, then the delta), so
// a resumed turn keeps in its history the data the delta does not repeat (owner's finding P1 of 16 November).
//
// ResumeOnly forbids the computer any start of the turn from the whole input (D-149): Core sets it for a turn of a deleted agent, which
// goes on only in the sessions it already has. A computer that cannot go on in the native session the passport names refuses such a turn
// before the CLI is called (no_send, [ReasonAgentDeleted]); Core sends it only to a computer that announced [CapabilityWorkResumeOnlyV1].
type TaskSessionRun struct {
	Key          string `json:"key"`
	ResumeAfter  string `json:"resumeAfter,omitempty"`
	ResumePrompt string `json:"resumePrompt,omitempty"`
	Fingerprint  string `json:"fingerprint"`
	ResumeOnly   bool   `json:"resumeOnly,omitempty"`
}

// ReasonAgentDeleted is the stable code of a turn of a deleted agent that would begin a new session (D-149): Core rejects it at
// admission, and a computer refuses a [TaskSessionRun.ResumeOnly] turn it cannot go on with before the CLI is called.
const ReasonAgentDeleted = "agent_deleted"

// Valid reports whether the run session is one Core may freeze and a computer may read: the key and resume point of TaskSession, a fingerprint of 64
// hexadecimal digits, a resume prompt of bounded text exactly when there is a resume point, and ResumeOnly only with a resume point.
func (t TaskSessionRun) Valid() bool {
	hex := len(t.Fingerprint) == 64 && !strings.ContainsFunc(t.Fingerprint, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
	return hex && (TaskSession{Key: t.Key, ResumeAfter: t.ResumeAfter}).Valid() && utf8.ValidString(t.ResumePrompt) &&
		len(t.ResumePrompt) <= MaxContextBytes+MaxInstructionBytes+256 && (t.ResumePrompt == "") == (t.ResumeAfter == "") &&
		(!t.ResumeOnly || t.ResumeAfter != "")
}

// Bounds of a task session on the wire.
const (
	// MaxTaskSessionKeyBytes bounds the key and the execution request a session names.
	MaxTaskSessionKeyBytes = 160
)

// Valid reports whether the session has a key of the id alphabet, a resume point of the same alphabet or none, a delta of at most MaxContextBytes of
// text, and a delta only with a resume point.
func (t TaskSession) Valid() bool {
	token := func(s string) bool {
		return len(s) <= MaxTaskSessionKeyBytes && !strings.ContainsFunc(s, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' && r != ':'
		})
	}
	return t.Key != "" && token(t.Key) && token(t.ResumeAfter) && len(t.Delta) <= MaxContextBytes && utf8.ValidString(t.Delta) &&
		(t.Delta == "" || t.ResumeAfter != "")
}

// RequestBody names one execution request for status or cancel.
type RequestBody struct {
	ExecutionRequestID string `json:"executionRequestId"`
}

// HostRegisterRequest is the host request of HostRegisterPathFormat.
type HostRegisterRequest struct {
	wire.Header
	RegisterBody
}

// HostSubmitRequest is the host request of HostSubmitPathFormat.
type HostSubmitRequest struct {
	wire.Header
	SubmitBody
}

// Validate checks the routed fields of a host submit before relay.
func (r HostSubmitRequest) Validate() error { return r.validate() }

// HostRequest is the host request of the status and cancel routes.
type HostRequest struct {
	wire.Header
	RequestBody
}

// Authority is built by Orchestrator only from the verified personal worker of
// the signing host; Core trusts it only from the Orchestrator issuer.
type Authority struct {
	OwnerID          string `json:"ownerId"`
	HostID           string `json:"hostId"`
	WorkerGeneration int64  `json:"workerGeneration"`
	Executor         string `json:"executor"`
}

// RegisterRequest is the forwarded request of RegisterPath.
type RegisterRequest struct {
	wire.Header
	Authority Authority    `json:"authority"`
	Body      RegisterBody `json:"body"`
}

// Validate checks route negotiation on a forwarded registration.
func (r RegisterRequest) Validate() error { return r.Body.Validate() }

// SubmitRequest is the forwarded request of SubmitPath.
type SubmitRequest struct {
	wire.Header
	Authority Authority  `json:"authority"`
	Body      SubmitBody `json:"body"`
}

// Validate requires the forwarded grant to belong to the authenticated owner.
func (r SubmitRequest) Validate() error {
	if g := r.Body.RouteGrant; g != nil && g.Scope.OwnerID != r.Authority.OwnerID {
		return workleasev1.ErrInvalid
	}
	return r.Body.validate()
}

// Request is the forwarded request of StatusPath and CancelPath.
type Request struct {
	wire.Header
	Authority Authority   `json:"authority"`
	Body      RequestBody `json:"body"`
}

// RegisterResponse answers a registration.
type RegisterResponse struct {
	wire.Header
	WorkID         string `json:"workId"`
	ConfigRevision string `json:"configRevision"`
	// Replayed is true when the same registration was already recorded.
	Replayed bool `json:"replayed"`
	// ContainerID is the id Core gave the work (IMPL-067 B4 N6). The host worker names a run's work by it, so the local
	// core keeps it to answer which work folder belongs to a run. Empty in an answer of a Core that predates it.
	ContainerID string `json:"containerId,omitempty"`
	// CoreCapabilities are the protocol capabilities this Core offers for the work (IMPL-067 10B, K106), such as
	// CapabilityWorkCoop. A Core that predates the field sends none, and the host then works as before. The host
	// uses a capability for a work only when the answer to that work's registration named it.
	CoreCapabilities []string `json:"coreCapabilities,omitempty"`
	// ServiceLimits are the limits of the immutable policy Core froze for this registration, inherited from the first
	// registration unless an explicit PolicyChange revised the cooperator cap; absent for a work without service participants and from a
	// Core that predates the field. The host takes the limits of a work from this answer and from nothing earlier: the
	// assembly answer names the policy configured at that moment, which Core may have changed before the registration.
	ServiceLimits *ServiceLimits `json:"serviceLimits,omitempty"`
	// PolicyAck confirms only an explicit policy-only registration.
	PolicyAck *ServicePolicyAck `json:"policyAck,omitempty"`
	// RouteVersion and RouteGrant carry the Bridge allocation to persist
	// before Workcore selects a routed key. A legacy registration omits both.
	RouteVersion int                     `json:"routeVersion,omitempty"`
	RouteGrant   *workleasev1.RouteGrant `json:"routeGrant,omitempty"`
	// RegistrationDigest pins the authenticated registration including rebind.
	RegistrationDigest string `json:"registrationDigest,omitempty"`
}

// Validate checks the negotiated grant and binds it to the registered Work.
func (r RegisterResponse) Validate() error {
	if r.RouteVersion == 0 && r.RouteGrant == nil && r.RegistrationDigest == "" {
		return nil
	}
	g := r.RouteGrant
	if r.RouteVersion != workleasev1.RouteGrantVersion || g == nil || !g.Valid() ||
		g.Route != workleasev1.RouteBridge || g.Scope.WorkID != r.WorkID || g.Scope.ContainerID != r.ContainerID {
		return workleasev1.ErrInvalid
	}
	return nil
}

// MatchesRoute correlates the fields available in an archived reply. A grant
// is authorized for storage only after MatchesRegistration checks its digest
// and authenticated scope.
func (r RegisterResponse) MatchesRoute(b RegisterBody) bool {
	return wire.CheckVersion(r.V) == nil && r.Validate() == nil && r.WorkID == b.WorkID &&
		r.ConfigRevision == b.ConfigRevision && (r.RouteVersion == b.RouteVersion || r.RouteVersion == 0)
}

// MatchesRegistration authorizes storage of a grant only for the exact
// authenticated registration. If already known, the durable binding is also
// compared to the full grant scope.
func (r RegisterResponse) MatchesRegistration(req RegisterRequest, expected *workleasev1.WorkScope) bool {
	if wire.CheckVersion(req.V) != nil || req.Validate() != nil || !r.MatchesRoute(req.Body) {
		return false
	}
	if req.Body.RouteVersion == 0 || r.RouteVersion == 0 {
		// A legacy registration, or one whose Work has no route: Core declined the grant and the Work keeps the unrouted Bridge.
		return r.RegistrationDigest == "" && r.RouteGrant == nil
	}
	g := r.RouteGrant
	if g == nil || g.Scope.OwnerID != req.Authority.OwnerID || (expected != nil && g.Scope != *expected) {
		return false
	}
	digest, err := workleasev1.DigestOf(req)
	return err == nil && r.RegistrationDigest == digest
}

// Protocol capabilities of the work bridge, announced by a host (hostv1 capabilities) or by Core (RegisterResponse).
const (
	// CapabilityWorkFilesOutV1 is announced by Core in the answer to a registration when it announces the files of the texts of agents from
	// the projection and takes their bytes (IMPL-071 P7). The computer attaches files to a text of a work only when the answer to the
	// registration of that work named it; a Core that predates it names nothing, and such an action is refused to the agent.
	CapabilityWorkFilesOutV1 = "work_files_out_v1"
	// CapabilityWorkResourcesCoreV1 is announced by Core in the answer to a registration when it knows the action schema coop2 of the cooperator and
	// takes the resource of a work in the projection (IMPL-071, D-143). The computer selects coop2 for the cooperator of a work only when the answer
	// to the registration of that work named it. It is the same word the computers announce (CapabilityWorkResourcesV1), in the other direction.
	CapabilityWorkResourcesCoreV1 = CapabilityWorkResourcesV1
	// CapabilityWorkDecisionsCoreV1 is announced by Core in the answer to a registration when it reads the journal of decisions in the projection and knows
	// the action schema coop3 of the cooperator (IMPL-071, D-147). The computer selects coop3 for the cooperator of a work only when the answer to the
	// registration of that work named it. It is the same word the computers announce (CapabilityWorkDecisionsV1), in the other direction.
	CapabilityWorkDecisionsCoreV1 = CapabilityWorkDecisionsV1
	// CapabilityWorkHandoffCoreV1 is announced by Core in the answer to a registration when it knows the action schemas v3 and coop4 (IMPL-072,
	// D-148). The computer selects them for a work only when the answer to the registration of that work named it. It is the same word the
	// computers announce (CapabilityWorkHandoffV1), in the other direction.
	CapabilityWorkHandoffCoreV1 = CapabilityWorkHandoffV1
	// CapabilityWorkTaskSessionCoreV1 is announced by Core in the answer to a registration when it carries the session of a task to the computer and its
	// report back (IMPL-072 A1, D-148), for a work frozen with version 8 of the cooperator prompt. The same word as the computers announce.
	CapabilityWorkTaskSessionCoreV1 = CapabilityWorkTaskSessionV1
	// CapabilityWorkCoop is the cooperation protocol of IMPL-067 slice 10: the action schema v2, the messages
	// between participants and the records they leave in the journal. Both sides announce it when their release has
	// it; the announcement is switched on in slice 10F.
	CapabilityWorkCoop = "work_coop_v1"
	// CapabilityWorkCore is announced by a computer whose local work core runs now: the owner turned Work on, the core
	// passed the check against the signed release, and it answers on its socket (IMPL-067 B5c-2). The announcement is taken
	// back as soon as the core stops, fails the check or stops answering, so Core hands the creation of a work only to a
	// computer that can take it.
	CapabilityWorkCore = "work_core_v1"
	// CapabilityWorkCoreEnabled is announced by a computer of the release that has the work core whenever the owner turned
	// Work on for it (breans work on), whether or not the core runs. Without CapabilityWorkCore next to it, the
	// computer is "Work on, core not running": Core ends a creation that would wait for it at once with work_core_off. A
	// computer of an older release announces neither, and its creations are handed out as they were.
	CapabilityWorkCoreEnabled = "work_core_enabled_v1"
)

// Report statuses; see the B3 status table in IMPL-067.
const (
	StatusUnknownRequest  = "unknown_request"
	StatusPending         = "pending"
	StatusWaitingComputer = "waiting_computer"
	StatusRunning         = "running"
	StatusSucceeded       = "succeeded"
	StatusFailed          = "failed"
	StatusUnknownEffect   = "unknown_effect"
	StatusCancelled       = "cancelled"
)

// Report is Core's view of one execution request. RunID and JobID are set once
// known; Result for succeeded; Reason for failed, unknown_effect, cancelled and
// for a named wait.
type Report struct {
	wire.Header
	ExecutionRequestID string `json:"executionRequestId"`
	Status             string `json:"status"`
	RunID              string `json:"runId,omitempty"`
	JobID              string `json:"jobId,omitempty"`
	Result             string `json:"result,omitempty"`
	Reason             string `json:"reason,omitempty"`
	// Continuation is how the turn of a succeeded run of a task session began on the computer: "resumed" in the native session of the task
	// or "reconstructed" from the whole Work data (IMPL-072 A1, D-148); empty for every other run and for a Core or computer that predates it.
	Continuation string `json:"continuation,omitempty"`
	// ContextTokens is the size of the context of a succeeded run as its CLI measured it at its last call to the model, in tokens (IMPL-072 A2): what the
	// work core compares with the budget of the session of the task besides its own estimate. Zero when the CLI reported no usage.
	ContextTokens int64 `json:"contextTokens,omitempty"`
	// OutputTokens are the output tokens of the same run as its CLI reported them (owner's finding P2 of 16 November): the answer is not in the
	// measured context, so the work core adds them to it. Zero when the CLI reported none or ContextTokens is zero.
	OutputTokens int64 `json:"outputTokens,omitempty"`
}

// ServicePolicyChange is an owner-requested cap revision with optimistic concurrency against the preceding policy.
type ServicePolicyChange struct {
	PreviousRevision       string `json:"previousRevision"`
	PreviousPolicyDigest   string `json:"previousPolicyDigest"`
	CooperatorTurnsPerHour int    `json:"cooperatorTurnsPerHour"`
	// The other limits of the service policy (IMPL-069): zero leaves the value the previous policy holds. They are
	// omitted when zero, so a request stored before they existed keeps its encoding and its comparison.
	AmbientTurnsPerHour int   `json:"ambientTurnsPerHour,omitempty"`
	InboxTurnsPerHour   int   `json:"inboxTurnsPerHour,omitempty"`
	NoProgressTurns     int   `json:"noProgressTurns,omitempty"`
	ContinuesPerItem    int   `json:"continuesPerItem,omitempty"`
	AnswerWindowMs      int64 `json:"answerWindowMs,omitempty"`
	ProviderDeferralMs  int64 `json:"providerDeferralMs,omitempty"`
	ReconsiderMinMs     int64 `json:"reconsiderMinMs,omitempty"`
	ReconsiderMaxMs     int64 `json:"reconsiderMaxMs,omitempty"`
	// TurnTimeoutMs is the deadline of one turn of the work, ms (IMPL-071): positive sets it, zero leaves the value the previous
	// policy holds. ResetTurnTimeout takes the set value away, so the work uses Core's configured deadline again; it is never
	// named together with a positive TurnTimeoutMs. Both are omitted when empty, so a request stored before they existed keeps
	// its encoding and its comparison.
	TurnTimeoutMs    int64 `json:"turnTimeoutMs,omitempty"`
	ResetTurnTimeout bool  `json:"resetTurnTimeout,omitempty"`
	// SessionBudgetTokens and SessionPressurePercent are the budget of the session of a task, in tokens, and the share of it, in percent, at which
	// the cooperator is told (IMPL-072, D-148): positive sets the value, zero leaves the value the previous policy holds. Their bounds are the
	// domain's (work.CheckSessionLimits). Both are omitted when zero, so a request stored before they existed keeps its encoding and its comparison.
	SessionBudgetTokens    int64 `json:"sessionBudgetTokens,omitempty"`
	SessionPressurePercent int   `json:"sessionPressurePercent,omitempty"`
	// SessionParticipants are the settings of the session of a task for single participants of the work (IMPL-072, D-148): a list that is not
	// empty replaces the one the previous policy holds, ResetSessionParticipants takes it away, and neither leaves it; they are never named
	// together. Both are omitted when empty, so a request stored before they existed keeps its encoding and its comparison.
	SessionParticipants      []SessionSetting `json:"sessionParticipants,omitempty"`
	ResetSessionParticipants bool             `json:"resetSessionParticipants,omitempty"`
}

// Equal reports whether two policy changes ask for the same: every limit and the settings of the participants in order, an empty list and
// none alike. A change holds a list, so it is not comparable with ==.
func (c ServicePolicyChange) Equal(o ServicePolicyChange) bool {
	a, b := c.SessionParticipants, o.SessionParticipants
	c.SessionParticipants, o.SessionParticipants = nil, nil
	return reflect.DeepEqual(c, o) && slices.Equal(a, b)
}

// ServicePolicyAck confirms the exact immutable policy stored for a policy-only registration.
type ServicePolicyAck struct {
	ServicePolicyChange
	PolicyDigest string `json:"policyDigest"`
}
