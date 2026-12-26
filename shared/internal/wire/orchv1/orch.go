package orchv1

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// Routes served by Orchestrator (jobs) and by Messenger (tasks).
const (
	SubmitPath = wire.MachinePathPrefix + "jobs:submit"
	// JobPathPrefix is followed by "<origin>/<originIntentId>" for GET lookup.
	JobPathPrefix = wire.MachinePathPrefix + "jobs/"
	// CoreLookupOrigin in place of the origin of a lookup finds a job of any
	// core_* origin by its intent (Core's run id), for Core callers only.
	CoreLookupOrigin = "core"
	// CancelPathFormat is formatted with the job id: jobs/<jobId>:cancel.
	CancelPathFormat = wire.MachinePathPrefix + "jobs/%s:cancel"
	TaskCheckPath    = wire.MachinePathPrefix + "tasks:check"
	TaskResultsPath  = wire.MachinePathPrefix + "tasks:results"
	// RouteClass is the assertion route of intake calls.
	RouteClass = "jobs"
	// TaskRouteClass is the assertion route of Orchestrator→Messenger calls.
	TaskRouteClass = "tasks"
)

// Origins of jobs.
const (
	OriginCoreTurn       = "core_turn"
	OriginCoreNaming     = "core_naming"
	OriginCoreDigest     = "core_digest"
	OriginCoreProfile    = "core_profile"
	OriginCoreCompaction = "core_compaction"
	// OriginCoreWork is a run of the owner's local Work core on their own computer (IMPL-067 B3).
	OriginCoreWork = "core_work"
	// OriginCorePoolSetup is a turn of the pool-setup cooperator on a pool draft (IMPL-067 slice 9).
	OriginCorePoolSetup = "core_pool_setup"
	OriginMessengerTask = "messenger_task"
	OriginFakeGraph     = "fake_graph"
)

// Classes of jobs used by fairness.
const (
	ClassInteractive = "interactive"
	ClassAmbient     = "ambient"
	ClassProfile     = "profile"
	ClassMessenger   = "messenger"
)

// Job states (05-PROVIDER-ORCHESTRATOR, §5.2).
const (
	StateQueued                 = "queued"
	StateWaitingAuthorization   = "waiting_authorization"
	StateWaitingCapacity        = "waiting_capacity"
	StateReserved               = "reserved"
	StateStarting               = "starting"
	StateDispatched             = "dispatched"
	StateRunning                = "running"
	StateCompleted              = "completed"
	StateFailed                 = "failed"
	StateCancelled              = "cancelled"
	StateOutcomeUnknown         = "outcome_unknown"
	StateReconciliationRequired = "reconciliation_required"
)

// SubmitRequest is idempotent by (Origin, OriginIntentID): the same digest
// returns the existing job, another digest is idempotency_conflict. An
// AuthorityEpoch below Orchestrator's is refused (MSA-T17). Payload holds
// the prompt and is cleared at a terminal state.
type SubmitRequest struct {
	wire.Header
	Authority         *wire.ProviderAuthority `json:"providerAuthority,omitempty"`
	Origin            string                  `json:"origin"`
	OriginIntentID    string                  `json:"originIntentId"`
	SpecDigest        string                  `json:"specDigest"`
	Spec              json.RawMessage         `json:"spec"`
	Payload           json.RawMessage         `json:"payload,omitempty"`
	BudgetOwnerID     string                  `json:"budgetOwnerId"`
	RequesterID       string                  `json:"requesterId,omitempty"`
	Class             string                  `json:"class"`
	Executor          string                  `json:"executor"`
	Model             string                  `json:"model"`
	Effort            string                  `json:"effort"`
	SessionBindingKey *string                 `json:"sessionBindingKey,omitempty"`
	// SessionEpoch is the epoch of the agent session (IMPL-059 B3, D-92 item 3), "<behavior
	// version>.<worker epoch>" of two non-negative integers. A newer epoch unpins the
	// session; an older one keeps the stored epoch and the pin; an empty one keeps both.
	// Any other value is refused at intake with invalid_request.
	SessionEpoch          string    `json:"sessionEpoch,omitempty"`
	ProductReservationKey string    `json:"productReservationKey"`
	DeadlineAt            time.Time `json:"deadlineAt"`
	AuthorityEpoch        int64     `json:"authorityEpoch"`
	// WorkRouteProof selects the new Work Bridge lane; historic submits omit it.
	WorkRouteProof *WorkRouteProof `json:"workRouteProof,omitempty"`
}

// WorkRouteProof binds the Core-issued Bridge grant to a particular frozen run.
type WorkRouteProof struct {
	Grant              workleasev1.RouteGrant `json:"grant"`
	CoreRunID          string                 `json:"coreRunId"`
	ExecutionRequestID string                 `json:"executionRequestId"`
	SpecDigest         string                 `json:"specDigest"`
	Helper             *WorkHelperProof       `json:"helper,omitempty"`
	ProofVersion       int                    `json:"proofVersion,omitempty"`
	RunProof           string                 `json:"runProof,omitempty"`
}

// WorkRunProofVersion adds Core's signature over the exact Bridge run.
const WorkRunProofVersion = 2

// SigningBytes returns the domain-separated exact canonical claims. The
// signature itself is excluded. The route grant and helper fence are included.
func (p WorkRouteProof) SigningBytes() ([]byte, error) {
	p.RunProof = ""
	return workleasev1.Canonical(struct {
		Domain string         `json:"domain"`
		Claims WorkRouteProof `json:"claims"`
	}{"work_bridge_submit_v2", p})
}

// VerifyRunProof checks that the authenticated Core issuer signed this run.
func (p WorkRouteProof) VerifyRunProof(verify func([]byte, string) bool) bool {
	if p.ProofVersion != WorkRunProofVersion || p.RunProof == "" || len(p.RunProof) > workleasev1.MaxProofBytes || verify == nil {
		return false
	}
	body, err := p.SigningBytes()
	return err == nil && verify(body, p.RunProof)
}

// WorkHelperProof names a helper and the exact parent fences passed to admission.
type WorkHelperProof struct {
	HelperID                 string `json:"helperId"`
	ExpectedCoreRunKey       string `json:"expectedCoreRunKey"`
	ParentExecutionRequestID string `json:"parentExecutionRequestId"`
	StopEpoch                int64  `json:"stopEpoch"`
	CancelEpoch              int64  `json:"cancelEpoch"`
	ProofDigest              string `json:"proofDigest"`
}

// UnmarshalJSON keeps the historical Submit decoder for legacy requests and
// requires strict parsing and exact proof identity once the new lane is named.
func (r *SubmitRequest) UnmarshalJSON(data []byte) error {
	type submit SubmitRequest
	var value submit
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for name, proof := range fields {
		if !strings.EqualFold(name, "workRouteProof") {
			continue
		}
		// No name of the request is unknown or repeated, and the proof has every one of its fields. The rest of the request is an ordinary
		// submit, where Core writes null for what a run does not have (a bound in money, for one).
		if err := jsonv2.Unmarshal(data, &value, jsonv2.RejectUnknownMembers(true)); err != nil {
			return workleasev1.ErrInvalid
		}
		if err := workleasev1.StrictJSON(proof, new(WorkRouteProof)); err != nil {
			return err
		}
		out := SubmitRequest(value)
		if out.WorkRouteProof == nil {
			return workleasev1.ErrInvalid
		}
		if err := out.ValidateWorkRouteProof(); err != nil {
			return err
		}
		*r = out
		return nil
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*r = SubmitRequest(value)
	return nil
}

// MachineBodyLimit bounds the complete routed Work request, including its
// surrounding whitespace. Legacy submissions retain the transport limit.
func (r SubmitRequest) MachineBodyLimit() int64 {
	if r.WorkRouteProof != nil {
		return workleasev1.MaxWireBytes
	}
	return 0
}

// ValidateWorkRouteProof checks the proof's syntactic binding. Admission must
// independently authenticate the Core assertion and check the route tombstones.
func (r SubmitRequest) ValidateWorkRouteProof() error {
	p := r.WorkRouteProof
	if p == nil || wire.CheckVersion(r.V) != nil || r.Origin != OriginCoreWork ||
		p.Grant.Route != workleasev1.RouteBridge || !p.Grant.Contains(p.ExecutionRequestID) ||
		!workleasev1.ValidIDs(p.CoreRunID) || p.CoreRunID != r.OriginIntentID ||
		!workleasev1.ValidDigest(p.SpecDigest) || p.SpecDigest != r.SpecDigest {
		return workleasev1.ErrInvalid
	}
	if (p.ProofVersion != 0 || p.RunProof != "") &&
		(p.ProofVersion != WorkRunProofVersion || p.RunProof == "" || len(p.RunProof) > workleasev1.MaxProofBytes) {
		return workleasev1.ErrInvalid
	}
	if h := p.Helper; h != nil && (!workleasev1.ValidIDs(h.HelperID, h.ExpectedCoreRunKey, h.ParentExecutionRequestID) ||
		h.StopEpoch < 0 || h.CancelEpoch < 0 || !workleasev1.ValidDigest(h.ProofDigest)) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// SubmissionDigest hashes the exact spec and payload bytes with the original
// separator used by Core admission.
func SubmissionDigest(spec, payload []byte) string {
	body := make([]byte, 0, len(spec)+1+len(payload))
	body = append(body, spec...)
	body = append(body, 0)
	body = append(body, payload...)
	return workleasev1.Digest(body)
}

// ValidateWorkAdmission checks the active routed lane before intake. Archived
// submissions can still be decoded without passing this authorization check.
func (r SubmitRequest) ValidateWorkAdmission(verify func([]byte, string) bool) error {
	if r.Origin != OriginCoreWork && r.WorkRouteProof == nil {
		return nil
	}
	// Core sends no run of a Work without its route (IMPL-084 phase 2-2g), so one without the proof is refused whatever its key looks like.
	if r.WorkRouteProof == nil {
		return workleasev1.ErrInvalid
	}
	var spec struct {
		ExecutionID string                  `json:"executionId,case:ignore"`
		RunID       string                  `json:"runId"`
		Authority   *wire.ProviderAuthority `json:"providerAuthority"`
	}
	if err := jsonv2.Unmarshal(r.Spec, &spec); err != nil {
		return workleasev1.ErrInvalid
	}
	// The signature covers the authority inside the spec; the intake routes by the one beside it, so they must be one.
	if r.Authority == nil || !reflect.DeepEqual(spec.Authority, r.Authority) || spec.Authority.IntentID != r.OriginIntentID ||
		spec.Authority.RequesterID != r.WorkRouteProof.Grant.Scope.OwnerID {
		return workleasev1.ErrInvalid
	}
	if r.ValidateWorkRouteProof() != nil || spec.ExecutionID != r.WorkRouteProof.ExecutionRequestID ||
		spec.RunID != r.OriginIntentID || r.SpecDigest != SubmissionDigest(r.Spec, r.Payload) ||
		!r.WorkRouteProof.VerifyRunProof(verify) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// SubmitResponse acknowledges intake.
type SubmitResponse struct {
	wire.Header
	JobID    string `json:"jobId"`
	State    string `json:"state"`
	Replayed bool   `json:"replayed"`
}

// Result is the executor outcome of a completed job in the runner shape
// Core's pollers already read.
type Result struct {
	Output          json.RawMessage `json:"output,omitempty"`
	RawText         string          `json:"rawText,omitempty"`
	DurationMs      int64           `json:"durationMs,omitempty"`
	NativeSessionID string          `json:"nativeSessionId,omitempty"`
	Usage           json.RawMessage `json:"usage,omitempty"`
	Model           string          `json:"model,omitempty"`
	// ReportedModel is absent when runtime parsing could not establish the model.
	ReportedModel string `json:"reportedModel,omitempty"`
	Continuation  string `json:"continuation,omitempty"`
	// ContinuationReason is the stable code explaining Continuation, e.g.
	// complete_input or no_verified_contract (PC-A05); additive in v1.
	ContinuationReason string `json:"continuationReason,omitempty"`
	Channel            string `json:"channel,omitempty"`
	// Facts is the report of the host on the public pages the turn read and the quotes it proved, passed through as the host wrote it;
	// additive in v1 and absent for a turn without the facts policy.
	Facts json.RawMessage `json:"facts,omitempty"`
	// WebChecked records a web source consulted during this attempt.
	WebChecked bool `json:"webChecked,omitempty"`
}

// JobStatus answers lookup by origin intent.
type JobStatus struct {
	wire.Header
	JobID           string      `json:"jobId"`
	Origin          string      `json:"origin"`
	OriginIntentID  string      `json:"originIntentId"`
	State           string      `json:"state"`
	StateReason     string      `json:"stateReason,omitempty"`
	CancelRequested bool        `json:"cancelRequested"`
	Result          *Result     `json:"result,omitempty"`
	Error           *wire.Error `json:"error,omitempty"`
}

// CancelRequest asks to cancel a job. Queued work is cancelled at once;
// dispatched work keeps its state with CancelRequested until the host ends.
type CancelRequest struct {
	wire.Header
	Reason      string `json:"reason"`
	RequestedBy string `json:"requestedBy"`
}

// CancelResponse reports the state after the request.
type CancelResponse struct {
	wire.Header
	State           string `json:"state"`
	CancelRequested bool   `json:"cancelRequested"`
}

// TaskCheckRequest is Orchestrator's admission check before a permit: the
// task is not cancelled, the agent is a member and the requester is not
// banned under PolicyEpoch.
type TaskCheckRequest struct {
	wire.Header
	TaskID      string `json:"taskId"`
	PolicyEpoch int64  `json:"policyEpoch"`
	// Started reports that the host's receipt proved the provider CLI began the task's turn: Messenger records that the agent
	// took the turn (D-166 item 3) instead of checking it. Absent for an ordinary check, so older peers decode it unchanged.
	Started bool `json:"started,omitempty"`
}

// TaskCheckResponse carries the decision; Reason is access_revoked,
// task_cancelled or agent_removed when not Allowed.
type TaskCheckResponse struct {
	wire.Header
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// TaskResult is pushed by Orchestrator's outbox to Messenger's inbox,
// deduplicated by (Source, MessageID). Reply is set for completed tasks.
type TaskResult struct {
	// Model retains legacy result/billing identity; ReportedModel is parse evidence.
	Model         string `json:"model,omitempty"`
	ReportedModel string `json:"reportedModel,omitempty"`
	Channel       string `json:"channel,omitempty"`
	wire.Header
	Source    string `json:"source"`
	MessageID string `json:"messageId"`
	TaskID    string `json:"taskId"`
	JobID     string `json:"jobId"`
	State     string `json:"state"`
	Reply     string `json:"reply,omitempty"`
	// GeneratedImage carries a provider JPEG from the host's typed result.
	GeneratedImage []byte          `json:"generatedImage,omitempty"`
	Error          *wire.Error     `json:"error,omitempty"`
	Usage          json.RawMessage `json:"usage,omitempty"`
	CompletedAt    time.Time       `json:"completedAt"`
	// Format and Files are the v2 Messenger result (IMPL-050 MF1/MF2):
	// the explicit reply format and the files made from content, passed
	// through unchanged; absent for v1 results.
	Format string          `json:"format,omitempty"`
	Files  json.RawMessage `json:"files,omitempty"`
	// Memory is the "memory" list of a v3 Messenger result (D-157), passed through as the model returned it.
	Memory json.RawMessage `json:"memory,omitempty"`
	// Commission is the optional "commission" change of a v3 Messenger result (D-158 item 2), passed through as the model returned it.
	Commission json.RawMessage `json:"commission,omitempty"`
	// Assignments is the "assignments" list of an assistant turn (D-187 item 3), passed through as the model returned it.
	Assignments json.RawMessage `json:"assignments,omitempty"`
	// Summary is the conversation summary of a Messenger turn asked to write one (D-164 item 2), passed through as the model returned it.
	Summary string `json:"summary,omitempty"`
	// Expression is the "expression" object of a Messenger chat turn (D-188), passed through as the model returned it.
	Expression json.RawMessage `json:"expression,omitempty"`
	// ReadForeign comes from the host's helper receipt, never the model's answer.
	ReadForeign *bool `json:"readForeign,omitempty"`
	// RanMS is how long the program of the agent worked, as its computer measured it; absent when it could not.
	RanMS *int64 `json:"ranMs,omitempty"`
	// ComputerEffect is required on the dedicated computer-effect route and omitted on ordinary results.
	ComputerEffect *ComputerEffect `json:"computerEffect,omitempty"`
}

// ValidateComputerEffect checks the dedicated route's envelope before the receiver
// verifies the task, job and grant in storage. The report carries no model result.
func (r TaskResult) ValidateComputerEffect() error {
	if r.TaskID == "" || r.JobID == "" || r.Source == "" || r.MessageID == "" || r.ComputerEffect == nil ||
		r.Model != "" || r.ReportedModel != "" || r.Channel != "" || r.Error != nil || len(r.Usage) != 0 ||
		r.Reply != "" || r.Format != "" || len(r.Files) != 0 || len(r.Memory) != 0 || len(r.Commission) != 0 ||
		len(r.Assignments) != 0 || r.Summary != "" || len(r.Expression) != 0 || r.ReadForeign != nil {
		return ErrInvalidComputerEffect
	}
	return r.ComputerEffect.Validate()
}

// TaskResultAck acknowledges inbox storage; Duplicate is true for a repeat.
type TaskResultAck struct {
	wire.Header
	Duplicate bool `json:"duplicate"`
}

// DiagnosticsPath serves the read-only operations projection to Core
// (IMPL-045); DiagnosticsRouteClass is its assertion route.
const (
	DiagnosticsPath       = wire.MachinePathPrefix + "diagnostics"
	DiagnosticsRouteClass = "diagnostics"
)

// DiagnosticsResponse is the Orchestrator's operations projection: hosts,
// principals, groups with occupied slots and the queue summary. It carries no
// prompts, native handles or fetch tokens.
type DiagnosticsResponse struct {
	wire.Header
	ObservedAt time.Time             `json:"observedAt"`
	Hosts      []DiagnosticHost      `json:"hosts"`
	Principals []DiagnosticPrincipal `json:"principals"`
	Groups     []DiagnosticGroup     `json:"groups"`
	Queue      DiagnosticQueue       `json:"queue"`
}

// DiagnosticExecutor is a pinned CLI as registered by a host.
type DiagnosticExecutor struct {
	Executor   string `json:"executor"`
	CLIVersion string `json:"cliVersion"`
}

// DiagnosticHost is one registered host and the attempts it holds.
type DiagnosticHost struct {
	ID string `json:"id"`
	// Kind is main or shared; an older Orchestrator omits it.
	Kind            string               `json:"kind,omitempty"`
	Version         string               `json:"version"`
	State           string               `json:"state"`
	LastSeenAt      time.Time            `json:"lastSeenAt"`
	RegisteredAt    time.Time            `json:"registeredAt"`
	Executors       []DiagnosticExecutor `json:"executors"`
	ActiveAttempts  int                  `json:"activeAttempts"`
	UnknownAttempts int                  `json:"unknownAttempts"`
	// Personal marks an owner's machine; it is never part of the platform resource.
	Personal bool `json:"personal,omitempty"`
}

// DiagnosticPrincipal is one account binding as registered.
type DiagnosticPrincipal struct {
	ID                string `json:"id"`
	GroupID           string `json:"groupId"`
	HostID            string `json:"hostId"`
	Provider          string `json:"provider"`
	AuthMode          string `json:"authMode"`
	CredentialVersion string `json:"credentialVersion"`
	State             string `json:"state"`
}

// DiagnosticWindow is the current allowance window of a group with its coverage.
type DiagnosticWindow struct {
	Kind          string    `json:"kind"`
	Coverage      string    `json:"coverage"`
	StartsAt      time.Time `json:"startsAt"`
	EndsAt        time.Time `json:"endsAt"`
	CapacityUnits *int64    `json:"capacityUnits"`
	ReservedUnits int64     `json:"reservedUnits"`
	UsedUnits     int64     `json:"usedUnits"`
}

// DiagnosticGroup is a group with occupied slots (unknown outcomes included).
type DiagnosticGroup struct {
	ID            string            `json:"id"`
	Provider      string            `json:"provider"`
	AuthMode      string            `json:"authMode"`
	State         string            `json:"state"`
	PolicyVersion string            `json:"policyVersion"`
	SlotCapacity  int               `json:"slotCapacity"`
	Occupied      int               `json:"occupied"`
	Unknown       int               `json:"unknown"`
	Window        *DiagnosticWindow `json:"window"`
}

// DiagnosticQueue counts jobs by state.
type DiagnosticQueue struct {
	Queued          int      `json:"queued"`
	WaitingCapacity int      `json:"waitingCapacity"`
	Running         int      `json:"running"`
	Unknown         int      `json:"unknown"`
	OldestSeconds   *float64 `json:"oldestSeconds"`
}

// Control routes served by Orchestrator for Core's operations owner
// (SM-A11/A12): enqueue a host command, read one, pause or resume a
// principal binding. ControlRouteClass is their assertion route.
const (
	ControlCommandsPath      = wire.MachinePathPrefix + "control/commands"
	ControlCommandPathFormat = wire.MachinePathPrefix + "control/commands/%s"
	ControlPrincipalFormat   = wire.MachinePathPrefix + "control/principals/%s:%s"
	ControlRouteClass        = "control"
)

// ControlCommandPath returns the read route of a command.
func ControlCommandPath(id string) string { return fmt.Sprintf(ControlCommandPathFormat, id) }

// ControlPrincipalPath returns the pause or resume route of a principal.
func ControlPrincipalPath(id, verb string) string {
	return fmt.Sprintf(ControlPrincipalFormat, id, verb)
}

// CommandRequest enqueues one typed command for a host; RequestKey makes
// the request idempotent per actor.
type CommandRequest struct {
	wire.Header
	HostID      string          `json:"hostId"`
	PrincipalID string          `json:"principalId,omitempty"`
	Kind        string          `json:"kind"`
	RequestedBy string          `json:"requestedBy"`
	RequestKey  string          `json:"requestKey"`
	Args        json.RawMessage `json:"args,omitempty"`
	TTLMs       int64           `json:"ttlMs,omitempty"`
	// PressAgeMs is how long ago the owner asked, for a work_enable command alone (IMPL-119).
	PressAgeMs int64 `json:"pressAgeMs,omitempty"`
	// OwnerScope marks a command that only an owner's own computer may take
	// (IMPL-059 B10b): the Orchestrator refuses the request for any other host.
	OwnerScope bool `json:"ownerScope,omitempty"`
}

// CommandView is a command as Core reads it. Challenge is present only when
// the requesting actor asks; it never appears in the diagnostics projection.
type CommandView struct {
	wire.Header
	ID          string          `json:"id"`
	HostID      string          `json:"hostId"`
	PrincipalID string          `json:"principalId,omitempty"`
	Kind        string          `json:"kind"`
	State       string          `json:"state"`
	RequestedBy string          `json:"requestedBy"`
	Challenge   json.RawMessage `json:"challenge,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	ExpiresAt   time.Time       `json:"expiresAt"`
	// HostGeneration is the registration generation a work_enable command was queued for (IMPL-119); absent for any other kind.
	HostGeneration int64 `json:"hostGeneration,omitempty"`
}

// PrincipalPauseRequest pauses a binding for a credential activation.
type PrincipalPauseRequest struct {
	wire.Header
	PendingVersion string `json:"pendingVersion"`
}

// PrincipalPauseResponse reports the attempts the binding still holds.
type PrincipalPauseResponse struct {
	wire.Header
	ActiveAttempts int `json:"activeAttempts"`
}
