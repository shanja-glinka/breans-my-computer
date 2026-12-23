package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// Intake stores submissions. Submit is idempotent by (origin, intent): the
// same digest returns the existing job with created=false, another digest
// returns [orch.ErrIdempotencyConflict], an epoch below the authority epoch
// returns [orch.ErrStaleEpoch]. The job and its idempotency key commit together.
type Intake interface {
	Submit(ctx context.Context, s orch.Submission) (orch.Job, bool, error)
	SubmitGraph(ctx context.Context, g GraphSubmission) ([]orch.Job, error)
	JobByIntent(ctx context.Context, origin orch.Origin, intentID string) (orch.Job, error)
	// CoreJobByIntent finds a job of any core_* origin by its intent.
	CoreJobByIntent(ctx context.Context, intentID string) (orch.Job, error)
}

// Canceller applies cancel to one job by §5.2: waiting jobs end at once,
// reserved and starting ones release their holds, possibly sent ones only
// record the request. Unknown ids return [orch.ErrNotFound].
type Canceller interface {
	Cancel(ctx context.Context, jobID string) (orch.Job, error)
}

// Admission reserves slot, window, principal, session binding and a new
// fenced attempt for one job of the group in one transaction (MSA-A02). ok is
// false when nothing could be reserved; then no hold exists.
type Admission interface {
	Groups(ctx context.Context) ([]string, error)
	Assign(ctx context.Context, req AssignRequest) (orch.Attempt, bool, error)
}

// PermitLedger lists reserved attempts of the given allowance groups that
// still wait for a permit and
// records the permit outcome: issued offers the attempt to its host, denied
// and timeout release every hold because no envelope was delivered. lease is
// how long an offered attempt waits for the host's dispatching ack.
type PermitLedger interface {
	PendingPermits(ctx context.Context, groups []string, limit int) ([]orch.Attempt, error)
	RecordPermit(ctx context.Context, attemptID string, outcome PermitOutcome, reason string, lease time.Duration) error
}

// PermitAuthority is the Core product budget owner (MSA-A01). Issue is
// idempotent by attempt; NoSend reports a proven unsent attempt; Settle
// reports usage once per receipt key.
type PermitAuthority interface {
	Issue(ctx context.Context, req PermitRequest) (PermitVerdict, error)
	NoSend(ctx context.Context, reservationKey, attemptID string) error
	Settle(ctx context.Context, s Settlement) error
}

// DispatchAuthority checks current funding, source ACL and exact route
// generations without issuing or replaying a product permit. Errors and unknown
// policies never authorize disclosure or dispatch.
type DispatchAuthority interface {
	CheckDispatch(ctx context.Context, req PermitRequest) (PermitVerdict, error)
}

// HostRegistry records hosts and their principals. A registration older
// than the stored generation is refused with [orch.ErrStaleGeneration]; the
// same generation with another digest is [orch.ErrRegistrationConflict].
// Principals absent from the accepted inventory are withdrawn.
type HostRegistry interface {
	RegisterHost(ctx context.Context, r HostRegistration) (RegistrationResult, error)
}

// HostControl is the durable command inbox of hosts (SM-A11/A12).
type HostControl interface {
	Enqueue(ctx context.Context, req CommandRequest) (HostCommand, error)
	Command(ctx context.Context, id string) (HostCommand, error)
	ClaimCommands(ctx context.Context, hostID string) ([]HostCommand, error)
	UpdateCommand(ctx context.Context, hostID, id string, u HostCommandUpdate) error
	// PausePrincipal moves a binding to draining for a credential activation;
	// ResumePrincipal returns it to active once the new version is registered.
	PausePrincipal(ctx context.Context, id, pendingVersion string) (active int, err error)
	ResumePrincipal(ctx context.Context, id string) error
	ExpireCommands(ctx context.Context) (int, error)
}

// HostAssignments is the Orchestrator side of the host protocol. Heartbeat
// and Dispatching return [orch.ErrStaleFence] for a fence that no longer
// owns the attempt or an attempt of another host; Dispatching is the last
// point before a possible send.
type HostAssignments interface {
	Poll(ctx context.Context, hostID string, lease time.Duration) (Envelope, bool, error)
	// ReportProgram stores the update status of the personal program that a poll carries, with the time of the
	// report, in the same write as the host's last contact (IMPL-059 B15d).
	ReportProgram(ctx context.Context, hostID string, p ProgramStatus) error
	// SettleGoneTurns closes, with the process_gone receipt, the attempts of hostID left in
	// outcome_unknown whose lease has ended; the host has just reported that none of its turn
	// units is alive (IMPL-060). It returns how many were closed.
	SettleGoneTurns(ctx context.Context, hostID string) (int, error)
	Heartbeat(ctx context.Context, hostID, attemptID string, fence int64, lease time.Duration) (cancel bool, err error)
	Dispatching(ctx context.Context, hostID, attemptID string, fence int64, lease time.Duration) error
	// DispatchRequest reads the immutable authority and selected route of a
	// current attempt, after checking exact host, credential and generations.
	DispatchRequest(ctx context.Context, hostID, attemptID string, fence int64) (PermitRequest, error)
	// DenyDispatch closes a proven unsent offer, or requests cancellation when
	// the dispatching ack may already have allowed a provider send.
	DenyDispatch(ctx context.Context, hostID, attemptID string, fence int64, reason string) error
}

// ReceiptSink stores receipts of hostID's attempts idempotently by (attempt,
// kind, seq). A stale fence is stored with applied=false; usage is settled
// once whatever the fence. Receipts of another host's attempt are refused
// with [orch.ErrStaleFence].
type ReceiptSink interface {
	Record(ctx context.Context, hostID string, receipts []orch.Receipt) error
}

// Recovery expires leases and unknown outcomes; it never re-dispatches work
// that may have been sent.
type Recovery interface {
	Recover(ctx context.Context, p RecoveryPolicy) (RecoveryStats, error)
}

// OperationStore keeps logical external operations across attempts and
// hosts (MSA-A03). Begin returns perform=true only for a pending record.
type OperationStore interface {
	BeginOperation(ctx context.Context, op orch.Operation) (orch.Operation, bool, error)
	FinishOperation(ctx context.Context, key string, state orch.OperationState, receipt json.RawMessage) error
}

// OutboxRelay hands pending outbox messages to publish inside one
// transaction; a message is marked published only when publish succeeds.
type OutboxRelay interface {
	Relay(ctx context.Context, limit int, publish func(context.Context, OutboxMessage) error) (int, error)
}

// TaskGate is the Messenger admission check before a permit (MSG-08): the
// task is not cancelled, the agent is still a member and the requester is
// not banned. allowed=false carries the reason; an error means unknown and
// never counts as allowed.
type TaskGate interface {
	CheckTask(ctx context.Context, taskID string) (allowed bool, reason string, err error)
}

// TaskStartMarker tells Messenger that the host really started a task's turn (D-166 item 3): the first receipt of the CLI's own
// work for the current attempt. The mark goes through the outbox ([TopicMessengerTaskStarted]), so a failure is retried and
// never blocks the turn. It is optional on a [TaskResultSink]; idempotent on Messenger's side.
type TaskStartMarker interface {
	MarkTaskStarted(ctx context.Context, taskID string) error
}

// TaskResultSink delivers a job outcome to Messenger's inbox, idempotent by
// the message id.
type TaskResultSink interface {
	PublishTaskResult(ctx context.Context, r TaskResult) error
}

// DiagnosticsReader publishes the read-only operations projection (IMPL-045).
type DiagnosticsReader interface {
	Diagnostics(ctx context.Context) (Diagnostics, error)
}

// ReceiptJournal persists dispatch intent and receipt delivery across restarts.
// Begin is a durable, exclusive per-attempt fence; an existing entry must never run again.
// Dispatch persists the possible-send boundary before acknowledgement and spawn.
// Recover seals unfinished executions as possible sends before polling resumes.
type ReceiptJournal interface {
	Begin(context.Context, string, int64) (bool, error)
	Dispatch(context.Context, string, int64) error
	Recover(context.Context) error
	Put(context.Context, orch.Receipt) error
	Pending(context.Context) ([]orch.Receipt, error)
	Ack(context.Context, orch.Receipt) error
}

// ProvableTurn is a journal record of an interrupted attempt whose launcher turn the host
// may prove stopped by itself: its model run was assembled by the launcher under
// [orch.LauncherTurn] and no final receipt exists for it.
type ProvableTurn struct {
	AttemptID   string
	Fence       int64
	PrincipalID string
	// Turn is the launcher turn id of the model run.
	Turn string
}

// TurnProofJournal is the part of the host journal that keeps the proof of a turn's end
// (IMPL-059 B7). A journal that does not implement it leaves every interrupted attempt unproven.
type TurnProofJournal interface {
	// MarkTurn records, after the dispatch marker, that the launcher command of the attempt's
	// model run is assembled: from then on the attempt is provable. It is written before the
	// process is spawned. Marking again with the same principal changes nothing. It returns
	// [orch.ErrNotFound] for an attempt without a record, an error when the record has no
	// dispatch marker yet, and [orch.ErrStaleFence] for a record that already has a final
	// receipt (which stays unprovable); the caller then spawns nothing.
	MarkTurn(ctx context.Context, attemptID string, fence int64, principalID string) error
	// ProvableTurns lists the marked attempts that were started, have no final receipt other
	// than the host's own interrupted-dispatch one, and still wait for their proof. Once the
	// journal is recovered (the worker serves from then on) an attempt without that interrupted
	// receipt may be running in this process and is never listed.
	ProvableTurns(ctx context.Context) ([]ProvableTurn, error)
	// TurnGone records the proof as a `process_gone` error receipt (next sequence number) of the
	// attempt. [ErrTurnNotProvable] when a final receipt exists, which is delivered instead, or
	// the attempt may be running in this process.
	TurnGone(ctx context.Context, attemptID string, fence int64) error
}

// ErrTurnNotProvable means an attempt has a final receipt or may still be running in this
// process, so its turn is not proven.
var ErrTurnNotProvable = errors.New("attempt turn is not provable")

// ErrProofStoreFull means the launcher cannot take one more absence mark, so it proves no
// turn until the host reboots (the mark store is never trimmed).
var ErrProofStoreFull = errors.New("launcher absence mark store is full")
