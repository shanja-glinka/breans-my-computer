package workstate

import (
	"context"
	"errors"
	"time"
)

// Bounds of the local one-shot duty timer store. Active means pending or dispatching.
const (
	// TimerDutyCommandPrefix is the stable Work command id prefix used by Duty.Execute for timer events.
	TimerDutyCommandPrefix = "duty:"
	// TimerPendingPerOwnerLimit caps active timers across all registered works of one owner.
	TimerPendingPerOwnerLimit = 16
	// TimerEvaluationBatchLimit caps due timer rows examined by one scheduler pass.
	TimerEvaluationBatchLimit = 16
	// TimerDeliveryMaxAttempts bounds each timer's dispatch attempts, including a retry after restart.
	TimerDeliveryMaxAttempts = 5
	// TimerTextMaxBytes bounds reminder text and keeps a 16-row list well under the local socket answer limit.
	TimerTextMaxBytes = 8 << 10
)

// Timer statuses of the local one-shot duty timer store.
const (
	// TimerStatusPending is a timer whose due time has not yet been claimed.
	TimerStatusPending = "pending"
	// TimerStatusDispatching is a claimed timer that may be retried with its stable event id.
	TimerStatusDispatching = "dispatching"
	// TimerStatusDelivered is a timer whose duty event has a committed receipt.
	TimerStatusDelivered = "delivered"
	// TimerStatusCancelled is a timer cancelled before dispatch.
	TimerStatusCancelled = "cancelled"
	// TimerStatusFailed is a timer that reached a permanent refusal or the retry bound.
	TimerStatusFailed = "failed"
)

// Stable terminal failure reasons of a one-shot timer.
const (
	// TimerFailureAttemptsExhausted means every bounded duty delivery attempt failed transiently.
	TimerFailureAttemptsExhausted = "attempts_exhausted"
	// TimerFailureNoDutySlot means the work no longer has a participant with a duty role.
	TimerFailureNoDutySlot = "no_duty_slot"
	// TimerFailureEventConflict means another duty event used the same id with a different payload.
	TimerFailureEventConflict = "event_conflict"
	// TimerFailureWorkUnavailable means the work or duty event was permanently refused.
	TimerFailureWorkUnavailable = "work_unavailable"
)

// TimerRecord is a persisted one-shot duty event. OwnerID is proven from the registered work when it is inserted, not
// supplied by the socket caller. RetryAt is set before an attempt leaves the store so a process restart can resume it.
type TimerRecord struct {
	// WorkID names the registered work this timer will notify.
	WorkID string
	// OwnerID is read from the registered work and scopes the active timer budget.
	OwnerID string
	// EventID is the stable id that becomes the command id suffix of Duty.Execute.
	EventID string
	// DueAt is the absolute due time in UTC.
	DueAt time.Time
	// Text is the message accepted by the duty slot.
	Text string
	// Status is one of the TimerStatus values.
	Status string
	// Attempts is the number of persisted dispatch claims.
	Attempts int
	// SettlementOnly marks a claim returned after the persisted attempt bound; it is false on the fresh final attempt.
	SettlementOnly bool
	// RetryAt is the earliest time a claimed timer can be tried again.
	RetryAt time.Time
	// FailureCode is set only when Status is TimerStatusFailed.
	FailureCode string
}

// TimerStore persists one-shot timers alongside a work core's existing work state. Implementations enforce the active
// owner limit transactionally, and claim timers before calling the duty use case.
type TimerStore interface {
	// ScheduleTimer inserts one timer for a registered work. A same-id exact replay returns the prior row; a conflicting
	// payload is ErrFingerprintMismatch, and a full owner budget is ErrTimerLimit.
	ScheduleTimer(ctx context.Context, workID, eventID, text string, dueAt, now time.Time) (TimerRecord, error)
	// ActiveTimers returns the pending and dispatching timers of a registered work, oldest due first.
	ActiveTimers(ctx context.Context, workID string) ([]TimerRecord, error)
	// Timer returns a timer, including its terminal state, or ErrTimerNotFound.
	Timer(ctx context.Context, workID, eventID string) (TimerRecord, error)
	// CancelTimer cancels a pending timer. A timer whose dispatch has begun is not cancelable.
	CancelTimer(ctx context.Context, workID, eventID string) (TimerRecord, error)
	// ClaimDueTimers atomically claims a bounded batch due now, or whose dispatch retry is due. It persists each attempt
	// count and retry time before returning the rows. A row already at the attempt bound is returned for receipt
	// reconciliation; a fresh final attempt remains executable.
	ClaimDueTimers(ctx context.Context, now time.Time, limit int) ([]TimerRecord, error)
	// CompleteTimer marks the matching dispatch attempt delivered. An exact repeated completion is harmless.
	CompleteTimer(ctx context.Context, timer TimerRecord) error
	// FailTimer marks the matching dispatch attempt terminally failed with a stable failure code.
	FailTimer(ctx context.Context, timer TimerRecord, failureCode string) error
	// SettleExhaustedTimer checks the exact duty receipt and marks the capped attempt delivered when it committed, or
	// failed when it did not. The receipt check and status update are one transaction; this method never executes Duty.
	SettleExhaustedTimer(ctx context.Context, timer TimerRecord, fingerprint string) (TimerRecord, error)
}

// ReceiptReader reads the durable answer to one Work command.
type ReceiptReader interface {
	Receipt(ctx context.Context, workID, commandID string) (Receipt, bool, error)
}

// TimerRepository combines one-shot timers with the Work receipts needed to recover an interrupted duty dispatch.
type TimerRepository interface {
	TimerStore
	ReceiptReader
}

// Errors of the one-shot duty timer store.
var (
	// ErrTimerLimit reports that the owner's active timer budget is full.
	ErrTimerLimit = errors.New("the owner's active timer limit is reached")
	// ErrTimerNotFound reports that a timer does not exist for the named work and event id.
	ErrTimerNotFound = errors.New("the timer is not found")
	// ErrTimerNotCancelable reports that dispatch has begun or the timer is already terminal.
	ErrTimerNotCancelable = errors.New("the timer is no longer cancelable")
	// ErrTimerNotFuture reports that a new timer's due time is not in the future.
	ErrTimerNotFuture = errors.New("the timer due time must be in the future")
)
