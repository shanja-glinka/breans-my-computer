// Package workstate declares the ports of the local Work runtime (IMPL-067 B2):
// the durable store of one work's state with its journal, command receipts and
// outbox, and the executor that runs one attempt. The pure transitions live in
// pkg/threadcore/work; app/workruntime drives them through these ports and
// adapters/worksqlite implements the store.
package workstate

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Transition is one pure Work transition applied to the loaded state of a work
// inside the store transaction. It returns the next state, the journal events,
// the outgoing requests to put in the outbox, or a domain refusal.
type Transition func(s work.State) (work.State, []work.Event, []work.Outgoing, error)

// ResultCommitGuard identifies the attempt of a reconciliation result. A nonempty RunID must match the binding
// in the write transaction. LockCurrent takes the lock shared with the publisher of observations and returns an
// unlock function, or nil if the observation is stale. The store holds the lock through commit.
type ResultCommitGuard struct {
	ExecutionRequestID string
	RunID              string
	LockCurrent        func() func()
}

type resultCommitGuardKey struct{}

// WithResultCommitGuard supplies the guard for a result written through Apply or ApplySkillCompletion.
func WithResultCommitGuard(ctx context.Context, guard ResultCommitGuard) context.Context {
	return context.WithValue(ctx, resultCommitGuardKey{}, guard)
}

// ResultCommitGuardFrom returns the reconciliation guard, if the caller supplied one.
func ResultCommitGuardFrom(ctx context.Context) (ResultCommitGuard, bool) {
	guard, ok := ctx.Value(resultCommitGuardKey{}).(ResultCommitGuard)
	return guard, ok
}

// Receipt is the stored answer to one command of a work. Applied is true when
// the transition committed; otherwise Refusal holds the code of the
// deterministic domain refusal (see [RefusalCode]). FirstSeq and LastSeq bound
// the journal events the command wrote, zero when it wrote none. Replayed is
// set on the returned value only, when the receipt came from an earlier
// delivery of the same command.
type Receipt struct {
	WorkID      string
	CommandID   string
	Fingerprint string
	Applied     bool
	Refusal     string
	FirstSeq    int64
	LastSeq     int64
	At          time.Time
	Replayed    bool
}

// Store keeps the authoritative state of each work on the owner's machine.
type Store interface {
	// Apply runs fn on the current state of the work in one transaction keyed
	// by (workID, commandID). A domain refusal is returned both in the receipt
	// (Refusal) and as an error wrapping the sentinel of pkg/threadcore/work. A stored receipt with the same fingerprint is
	// returned as it is and fn is not called; another fingerprint returns
	// ErrFingerprintMismatch. A work that is not registered is passed as the
	// zero State. A domain refusal of fn is stored as a refusal receipt and
	// nothing else is written, unless the work is not registered; an
	// infrastructure error or a cancelled context writes nothing. The returned
	// state is the current state after the call, also on a refusal or replay. A stale ResultCommitGuard rolls back
	// the transition and receipt and returns ErrSupersededResult.
	Apply(ctx context.Context, workID, commandID, fingerprint string, fn Transition) (Receipt, work.State, error)
	// Load returns the current state of the work, or ErrUnknownWork.
	Load(ctx context.Context, workID string) (work.State, error)
}

// Catalog lists the works the store holds, for recovery after a restart.
type Catalog interface {
	// Works returns the ids of every registered work in ascending order.
	Works(ctx context.Context) ([]string, error)
}

// Pending is one undelivered outgoing request of the outbox, in the order it
// was written.
type Pending struct {
	ID       int64
	WorkID   string
	Outgoing work.Outgoing
}

// Outbox hands the outgoing requests written by [Store.Apply] to delivery.
type Outbox interface {
	// Pending lists up to limit undelivered requests, oldest first.
	Pending(ctx context.Context, limit int) ([]Pending, error)
	// MarkDeliveryAccepted remembers the executor's accepted response before applying its report.
	MarkDeliveryAccepted(ctx context.Context, id int64) error
	// AckDelivery marks one request delivered and reports a new ACK and whether Start accepted the execute request.
	AckDelivery(ctx context.Context, id int64) (acked, accepted bool, err error)
}

// ExecutionStatus is what the executor knows about one execution request.
type ExecutionStatus string

// Execution statuses.
const (
	// ExecutionUnknownRequest means the executor never accepted the request.
	ExecutionUnknownRequest ExecutionStatus = "unknown_request"
	// ExecutionRunning means the request was accepted and has not finished.
	ExecutionRunning ExecutionStatus = "running"
	// ExecutionPending means the executor holds the request and has not accepted it yet, so no run exists
	// and nothing is running. An execute request stays in the outbox and is submitted again with the same
	// execution request id; a cancel of such a request is not confirmed until the executor answers otherwise.
	ExecutionPending ExecutionStatus = "pending"
	// ExecutionSucceeded means the run finished with a result.
	ExecutionSucceeded ExecutionStatus = "succeeded"
	// ExecutionFailed means the run finished without a result and without an external effect.
	ExecutionFailed ExecutionStatus = "failed"
	// ExecutionUnknownEffect means the run ended and an external effect may have happened unconfirmed.
	ExecutionUnknownEffect ExecutionStatus = "unknown_effect"
	// ExecutionCancelled means the run was cancelled before it finished.
	ExecutionCancelled ExecutionStatus = "cancelled"
)

// ExecutionReport is the executor's view of one execution request. Result and
// Evidence are set for ExecutionSucceeded, Reason for the failed outcomes.
type ExecutionReport struct {
	ExecutionRequestID string
	Status             ExecutionStatus
	Result             string
	Evidence           []string
	Reason             string
	// RunID is the run of the job Core started for the request, once the executor knows it (IMPL-083 phase 2); empty before. The local core
	// keeps it per open attempt, so a change of the run wakes the reconciliation of that attempt alone.
	RunID string
	// Continuation is how the turn of a succeeded run of a task session began (work.ContinuationResumed or ContinuationReconstructed); empty when
	// the run had no session or the executor said nothing (IMPL-072 A1).
	Continuation string
	// ContextTokens is the size of the context of a succeeded run as its CLI measured it at its last call to the model (IMPL-072 A2); zero when unknown.
	ContextTokens int64
	// OutputTokens are the output tokens of that run as its CLI reported them, which the measured context does not hold; zero when unknown.
	OutputTokens int64
	// TreeFixed and TreeDigest are not reported by the executor: the work core of the computer sets them just before it records the
	// report, to the version of the tree of the work (empty when none could be fixed), so an acceptance of a part of a batch with
	// checks is compared with the version the checks passed on (IMPL-072 A7.5).
	TreeFixed  bool   `json:"-"`
	TreeDigest string `json:"-"`
	// Facts are what the computer itself knows of a run that ended without a result, set the same way (D-245).
	Facts *work.Evidence `json:"-"`
}

// ErrNotAccepted is returned by [Executor.Start] when the executor holds the execute request and has not
// accepted it yet, such as a submit that Core answers as pending or waiting for a computer. The request stays
// in the outbox and is submitted again with the same execution request id. Once the executor has answered so,
// a stop of the attempt is answered by a cancel of the same request, and the execute is not started again.
var ErrNotAccepted = errors.New("execute request not accepted yet")

// ErrAssistantScope reports that an assistant Work operation has no matching active local scope in the journal (IMPL-083 phase 4).
var ErrAssistantScope = errors.New("assistant Work scope is not active")

// LocalClaim is an owner message whose item the local assistant lane claimed for its own start (IMPL-083 phase 4 L4W): the item, the
// ordered input that made it ready, its text and its files, and the scope of the Work.
type LocalClaim struct {
	Scope   workleasev1.WorkScope
	ItemID  string
	InputID string
	WorkSeq int64
	Text    string
	// Files are the files the message carries, in the order of the message (IMPL-071 P7); empty for a message of text alone. A
	// message with files is not claimed: it stays with the general schedule, whose Bridge turn stages the files.
	Files []work.MessageFileFacts
}

// ErrAssistantConflict reports data that conflicts with what the assistant journal accepted under the same key (IMPL-083 phase 4).
var ErrAssistantConflict = errors.New("assistant Work operation conflicts with its journal")

// Executor runs attempts. Every method is idempotent by the execution request
// id, so delivering the same request again never starts a second run (§8 of
// the AFD contract). The real adapter goes through Core (B3).
type Executor interface {
	// Start submits the attempt described by req. A submit that is not accepted yet returns an error that
	// matches ErrNotAccepted, or a report with ExecutionPending.
	Start(ctx context.Context, req work.Outgoing) (ExecutionReport, error)
	// Status reports what is known about the request.
	Status(ctx context.Context, executionRequestID string) (ExecutionReport, error)
	// Cancel asks to stop the request and reports the executor's current view of it. Cancelling a finished
	// request is a no-op. Only a terminal report confirms the stop; a running or pending report does not.
	Cancel(ctx context.Context, executionRequestID string) (ExecutionReport, error)
}

// Registrar registers a work with the executor before any attempt of the work is started (IMPL-067 B3).
// The runtime writes one register request per new registration into the outbox, ahead of every execute
// request of the work, so delivery calls Register first and holds the attempts of the work until it returns
// nil.
type Registrar interface {
	// Register records the owner, the participants with their agents and the configuration revision of w.
	// Repeating the same registration answers nil. A *RefusedError is a final refusal: the runtime fails the
	// open attempts of the work with its reason and acknowledges the request. Any other error means the
	// registration is not confirmed, and the request stays in the outbox for the next delivery pass.
	Register(ctx context.Context, w work.Work) error
}

// RefusedError is the answer of a Registrar to a registration that the executor refuses for good, such as a
// forbidden or an invalid one. Reason is the refusal code; the runtime records it as the reason of every open
// attempt of the work.
type RefusedError struct {
	// Reason is the refusal code, recorded as the reason of each failed attempt.
	Reason string
}

// Error describes the refusal by its code.
func (e *RefusedError) Error() string { return "work registration refused: " + e.Reason }

// Sentinel errors of the store.
var (
	// ErrFingerprintMismatch reports a command id reused for another command.
	ErrFingerprintMismatch = errors.New("work command id reused with another payload")
	// ErrUnknownWork reports a work that is not registered in the store.
	ErrUnknownWork = errors.New("work is not registered")
	// ErrLocked reports that another process already owns the store.
	ErrLocked = errors.New("work store is owned by another process")
	// ErrSupersededResult reports that the reconciliation observation or its run binding changed before commit.
	ErrSupersededResult = errors.New("reconciliation observation changed before recording")
)

// RefusalCode returns the stored code of a deterministic domain refusal of
// pkg/threadcore/work and false for any other error.
//
// A refusal of an owner's command that has a code of its own (work.OwnerRefusalCode, such as not_held) is stored under
// that code, so a repeated command answers the same reason; it still matches its sentinel.
func RefusalCode(err error) (string, bool) {
	if code := work.OwnerRefusalCode(err); code != "" {
		return code, true
	}
	for _, r := range refusals() {
		if errors.Is(err, r.err) {
			return r.code, true
		}
	}
	return "", false
}

// RefusalError returns the domain refusal stored under code, or nil for an
// unknown code.
func RefusalError(code string) error {
	if refused := work.OwnerRefusal(code); refused != nil {
		return refused
	}
	for _, r := range refusals() {
		if r.code == code {
			return r.err
		}
	}
	return nil
}

// refusals lists the domain refusals in the order they are matched; the
// stale-revision refusal is checked before the conflict it may wrap.
func refusals() []struct {
	code string
	err  error
} {
	return []struct {
		code string
		err  error
	}{
		{"stale_revision", work.ErrStaleRevision},
		{"conflict", work.ErrConflict},
		{"ambiguous", work.ErrAmbiguous},
		{"not_found", work.ErrNotFound},
		{"invalid_transition", work.ErrInvalidTransition},
		{"forbidden", work.ErrForbidden},
		{"invalid", work.ErrInvalid},
	}
}

// Projection states of a work (IMPL-067 B3b). The empty state is the normal one. ProjectionBoundElsewhere stops the
// push and the site commands of the work until the owner rebinds it to this host. ProjectionBaseline makes the next
// push start with a fresh baseline, which a rebind to this host sets.
const (
	ProjectionNone           = ""
	ProjectionBoundElsewhere = "bound_elsewhere"
	ProjectionBaseline       = "baseline"
)

// ProjectionStatus is the push position of one work: the sequence Core confirmed last, and the projection state.
type ProjectionStatus struct {
	PushedSeq int64
	State     string
	LocalOnly bool
}

// JournalEvent is one stored event of the journal of a work, as the push sends it. Payload is the canonical JSON of
// the entities the event changed, and it is empty for an event written before the projection payload existed.
// Digest is the sha256 of the bytes the push carries for the event.
type JournalEvent struct {
	Seq        int64
	Kind       string
	ItemID     string
	CommandRef string
	Origin     string
	At         string
	Payload    []byte
	Digest     string
}

// Journal is the stored side of the push of a work's journal to Core. Writes that change the position or the
// projection state are durable before the call returns.
type Journal interface {
	// Projection returns the push position and the projection state of the work, or ErrUnknownWork.
	Projection(ctx context.Context, workID string) (ProjectionStatus, error)
	// SetPushedSeq stores the sequence Core confirmed last for the work.
	SetPushedSeq(ctx context.Context, workID string, seq int64) error
	// SetProjectionState stores one of the projection states of this package.
	SetProjectionState(ctx context.Context, workID, state string) error
	// JournalEvents returns up to limit stored events of the work with seq at least from, in order.
	JournalEvents(ctx context.Context, workID string, from int64, limit int) ([]JournalEvent, error)
	// Tail returns the sequence of the last stored event of the work, or 0 when it holds none, or ErrUnknownWork.
	Tail(ctx context.Context, workID string) (int64, error)
	// WriteBaseline writes the projection baseline of the work in one transaction: baseline_start, the snapshot
	// events and baseline_end, with the next consecutive sequence numbers and no domain transition. It clears the
	// ProjectionBaseline state and returns the sequence of baseline_start.
	WriteBaseline(ctx context.Context, workID string) (int64, error)
	// Receipt returns the stored receipt of a command of the work, when one exists.
	Receipt(ctx context.Context, workID, commandID string) (Receipt, bool, error)
}

// Errors of the link to Core that the push and the site commands act on.
var (
	// ErrBindingMismatch reports that Core holds the work bound to this host with another generation. The caller
	// registers the work again and continues.
	ErrBindingMismatch = errors.New("work is bound to this host with another generation")
	// ErrBoundElsewhere reports that Core holds the work bound to another host. The caller stops pushing and
	// polling for the work until the owner rebinds it.
	ErrBoundElsewhere = errors.New("work is bound to another host")
)

// PushAnswer is Core's answer to one push. ConfirmedSeq is Core's confirmed position of the work's current epoch,
// and ResyncFrom, when positive, is the sequence the push must continue from.
type PushAnswer struct {
	ConfirmedSeq int64
	ResyncFrom   int64
	// NeedBaseline is Core's request for a baseline: its epoch of the work is new and accepts only a baseline_start.
	NeedBaseline bool
	// AwaitingJournalCheckpoint asks a capable host to offer an empty push once it has sent all pending events.
	AwaitingJournalCheckpoint bool
}

// SiteCommand is one command of the owner's site that Core leased to this host. Args is the typed argument object
// of Op, validated by the local core again before it runs. DeliveryCount is how many times Core has handed the command
// out, this delivery included, so the local core can tell a first delivery from a later one (design Assignment).
type SiteCommand struct {
	CommandID      string
	WorkID         string
	Op             string
	Args           json.RawMessage
	CreatedAt      string
	DeliveryCount  int
	NativeNotAfter time.Time

	// WorkInput is the ordered provenance of a typed v4 command, or the exact gap tombstone of an input (IMPL-083 phase 4).
	// It is nil for an ordinary command, which is applied as before.
	WorkInput *workbridgev1.WorkInput

	// PublicationRejection is the rejected publication that Core delivers outside WorkSeq (IMPL-083 phase 4 L7). It is nil for every other command.
	PublicationRejection *workbridgev1.RejectedReceipt

	// PublicationVisible is the visible publication that Core delivers outside WorkSeq (IMPL-083 phase 4 P3). It is nil for every other command.
	PublicationVisible *workbridgev1.VisibleReceipt
}

// Outcomes of a site command acknowledgement.
const (
	AckAccepted        = "accepted"
	AckAlreadyAccepted = "already_accepted"
	AckRefused         = "refused"
)

// CommandAck is the local core's answer to one site command: accepted, already accepted, or refused with a domain
// code and a reason.
type CommandAck struct {
	CommandID string
	WorkID    string
	Outcome   string
	Code      string
	Reason    string

	// Input is the receipt of the typed input of an accepted typed command; Core advances the input only with it (IMPL-083 phase 4).
	// It is nil for an ordinary command.
	Input *workbridgev1.WorkInputAck

	// Publication is the receipt of a rejected publication that Workcore applied; Core clears its outbox only with it (IMPL-083 phase 4 L7).
	// It is nil for any other command.
	Publication *workbridgev1.WorkPublicationAck

	// Visible is the receipt of a visible publication that Workcore applied; Core clears its forward only with it (IMPL-083 phase 4 P3).
	// It is nil for any other command.
	Visible *workbridgev1.WorkVisibleAck
}

// PushStall is what the local core knows of a work whose events Core does not accept (IMPL-119): how many it holds, the sequence
// and the time of the first of them and the code of the last refusal.
type PushStall struct {
	WorkID   string
	Events   int64
	FirstSeq int64
	Since    time.Time
	Code     string
}

// PushStallReporter is a [Projector] that tells Core of the works whose events it does not accept, with the command polls it
// sends while the pushes are refused.
type PushStallReporter interface {
	// ReportPushStall records the stall of a work; the next command poll carries it.
	ReportPushStall(stall PushStall)
	// ClearPushStall forgets the stall of a work, once a push of it goes through.
	ClearPushStall(workID string)
}

// Projector is the link of the local core to Core for the work projection and the site commands (IMPL-067 B3b).
// Every call is made as this host; Core answers with the position it confirmed or with a refusal.
type Projector interface {
	// PushEvents sends consecutive events of one work, or an empty batch as the keep-alive of the connection. It returns
	// ErrBindingMismatch or ErrBoundElsewhere for the matching refusals, and another error otherwise.
	PushEvents(ctx context.Context, workID string, events []JournalEvent) (PushAnswer, error)
	// PollCommands leases up to limit site commands of the works bound to this host.
	PollCommands(ctx context.Context, limit int) ([]SiteCommand, error)
	// AckCommand reports the outcome of one leased command. An error leaves the command leased, so Core delivers it again.
	AckCommand(ctx context.Context, ack CommandAck) error
	// Rebind registers w with Core for this host as the owner's explicit move of the work. A *RefusedError is final.
	Rebind(ctx context.Context, w work.Work) error
}
