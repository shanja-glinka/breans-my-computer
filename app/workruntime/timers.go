package workruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TimerScheduler manages one-shot owner timers that become events for a work's existing duty role.
type TimerScheduler struct {
	works  workstate.Store
	timers workstate.TimerRepository
	duty   *Duty
	clock  ports.Clock
}

// NewTimerScheduler wires the timer commands and bounded dispatcher to one Work store, its timer store and the host clock.
func NewTimerScheduler(works workstate.Store, timers workstate.TimerRepository, clock ports.Clock) *TimerScheduler {
	return &TimerScheduler{works: works, timers: timers, duty: NewDuty(works), clock: clock}
}

// Schedule records a future one-shot event for an already registered work with a duty slot. The event id is explicit and
// an exact repeat keeps the original timer; the timer store enforces the owner's shared active limit atomically.
func (s *TimerScheduler) Schedule(ctx context.Context, workID string, req workv1.TimerSchedulePayload) (workv1.Timer, error) {
	if s.works == nil || s.timers == nil || s.clock == nil {
		return workv1.Timer{}, errors.New("workruntime: timer scheduler is not configured")
	}
	if err := validateTimerInput(workID, req); err != nil {
		return workv1.Timer{}, err
	}
	st, err := s.works.Load(ctx, workID)
	if err != nil {
		return workv1.Timer{}, err
	}
	dueAt, err := time.Parse(time.RFC3339Nano, req.At)
	if err != nil {
		return workv1.Timer{}, fmt.Errorf("%w: timer at must be an absolute RFC3339 timestamp", work.ErrInvalid)
	}
	previous, err := s.timers.Timer(ctx, workID, req.EventID)
	if err == nil {
		if !previous.DueAt.Equal(dueAt) || previous.Text != req.Text {
			return workv1.Timer{}, workstate.ErrFingerprintMismatch
		}
		return timerView(previous), nil
	}
	if !errors.Is(err, workstate.ErrTimerNotFound) {
		return workv1.Timer{}, err
	}
	if _, _, ok := st.DutyTarget(); !ok {
		return workv1.Timer{}, ErrNoDuty
	}
	now := s.clock.Now()
	record, err := s.timers.ScheduleTimer(ctx, workID, req.EventID, req.Text, dueAt, now)
	if err != nil {
		return workv1.Timer{}, err
	}
	return timerView(record), nil
}

// List returns the active timers of a registered work. The owner-wide limit bounds the result to at most 16 rows.
func (s *TimerScheduler) List(ctx context.Context, workID string) ([]workv1.Timer, error) {
	if _, err := s.works.Load(ctx, workID); err != nil {
		return nil, err
	}
	records, err := s.timers.ActiveTimers(ctx, workID)
	if err != nil {
		return nil, err
	}
	timers := make([]workv1.Timer, 0, len(records))
	for _, record := range records {
		timers = append(timers, timerView(record))
	}
	return timers, nil
}

// Inspect returns one timer by its explicit event id, including a terminal status.
func (s *TimerScheduler) Inspect(ctx context.Context, workID, eventID string) (workv1.Timer, error) {
	if _, err := s.works.Load(ctx, workID); err != nil {
		return workv1.Timer{}, err
	}
	record, err := s.timers.Timer(ctx, workID, eventID)
	if err != nil {
		return workv1.Timer{}, err
	}
	return timerView(record), nil
}

// Cancel cancels a timer only while it remains pending. Dispatching timers have crossed the cancellation boundary.
func (s *TimerScheduler) Cancel(ctx context.Context, workID, eventID string) (workv1.Timer, error) {
	if _, err := s.works.Load(ctx, workID); err != nil {
		return workv1.Timer{}, err
	}
	record, err := s.timers.CancelTimer(ctx, workID, eventID)
	if err != nil {
		return workv1.Timer{}, err
	}
	return timerView(record), nil
}

// DispatchDue claims and evaluates at most TimerEvaluationBatchLimit due events. A timer is persisted as dispatching before
// Duty.Execute; if that call committed but its answer was lost, the next pass reconciles its exact receipt before checking
// the current duty route. Capped attempts reconcile the receipt atomically before a terminal failure is recorded.
func (s *TimerScheduler) DispatchDue(ctx context.Context) (TimerDispatchSummary, error) {
	if s.timers == nil || s.duty == nil || s.clock == nil {
		return TimerDispatchSummary{}, errors.New("workruntime: timer dispatcher is not configured")
	}
	claimed, err := s.timers.ClaimDueTimers(ctx, s.clock.Now(), workstate.TimerEvaluationBatchLimit)
	if err != nil {
		return TimerDispatchSummary{}, fmt.Errorf("claim due duty timers: %w", err)
	}
	var result TimerDispatchSummary
	for _, timer := range claimed {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		commandID, prepared, err := prepareDuty(DutyRequest{WorkID: timer.WorkID, EventID: timer.EventID, Text: timer.Text})
		if err != nil {
			return result, fmt.Errorf("prepare duty timer %q: %w", timer.EventID, err)
		}
		if timer.SettlementOnly {
			settled, err := s.timers.SettleExhaustedTimer(ctx, timer, prepared.fingerprint)
			if err != nil {
				return result, fmt.Errorf("settle exhausted duty timer: %w", err)
			}
			switch settled.Status {
			case workstate.TimerStatusDelivered:
				result.Delivered++
			case workstate.TimerStatusFailed:
				result.Failed++
			default:
				return result, fmt.Errorf("exhausted duty timer %q settled as %q", timer.EventID, settled.Status)
			}
			continue
		}
		receipt, found, err := s.timers.Receipt(ctx, timer.WorkID, commandID)
		if err != nil {
			result.Retrying++
			continue
		}
		if found {
			if receipt.Fingerprint != prepared.fingerprint {
				if err := s.timers.FailTimer(ctx, timer, workstate.TimerFailureEventConflict); err != nil {
					return result, fmt.Errorf("record conflicting duty receipt: %w", err)
				}
				result.Failed++
				continue
			}
			if !receipt.Applied {
				if err := s.timers.FailTimer(ctx, timer, workstate.TimerFailureWorkUnavailable); err != nil {
					return result, fmt.Errorf("record refused duty receipt: %w", err)
				}
				result.Failed++
				continue
			}
			if err := s.timers.CompleteTimer(ctx, timer); err != nil {
				return result, fmt.Errorf("record recovered duty receipt: %w", err)
			}
			result.Delivered++
			continue
		}
		_, err = s.duty.Execute(ctx, DutyRequest{WorkID: timer.WorkID, EventID: timer.EventID, Text: timer.Text})
		if err != nil {
			if code, permanent := permanentTimerFailure(err); permanent {
				if failErr := s.timers.FailTimer(ctx, timer, code); failErr != nil {
					return result, fmt.Errorf("record timer failure: %w", failErr)
				}
				result.Failed++
				continue
			}
			result.Retrying++
			continue
		}
		if err := s.timers.CompleteTimer(ctx, timer); err != nil {
			return result, fmt.Errorf("record timer delivery: %w", err)
		}
		result.Delivered++
	}
	return result, nil
}

// TimerDispatchSummary reports one bounded dispatch pass without carrying timer text or infrastructure errors into logs.
type TimerDispatchSummary struct {
	Delivered int
	Retrying  int
	Failed    int
}

func timerView(record workstate.TimerRecord) workv1.Timer {
	return workv1.Timer{
		WorkID: record.WorkID, EventID: record.EventID, At: record.DueAt.UTC().Format(time.RFC3339Nano),
		Text: record.Text, Status: record.Status, Attempts: record.Attempts, FailureCode: record.FailureCode,
	}
}

func validateTimerInput(workID string, req workv1.TimerSchedulePayload) error {
	if workID == "" || len(workID) > workv1.MaxIDBytes || !utf8.ValidString(workID) || strings.ContainsFunc(workID, unicode.IsControl) ||
		req.EventID == "" || len("duty:"+req.EventID) > workv1.MaxIDBytes || !utf8.ValidString(req.EventID) ||
		strings.ContainsFunc(req.EventID, unicode.IsControl) {
		return fmt.Errorf("%w: a timer needs a work and a plain event id of at most %d bytes", work.ErrInvalid, workv1.MaxIDBytes-len("duty:"))
	}
	if req.Text == "" || len(req.Text) > workstate.TimerTextMaxBytes || !utf8.ValidString(req.Text) || strings.ContainsRune(req.Text, 0) {
		return fmt.Errorf("%w: a timer needs text of at most %d bytes", work.ErrInvalid, workstate.TimerTextMaxBytes)
	}
	if _, err := time.Parse(time.RFC3339Nano, req.At); err != nil {
		return fmt.Errorf("%w: timer at must be an absolute RFC3339 timestamp", work.ErrInvalid)
	}
	return nil
}

func permanentTimerFailure(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrNoDuty):
		return workstate.TimerFailureNoDutySlot, true
	case errors.Is(err, workstate.ErrFingerprintMismatch):
		return workstate.TimerFailureEventConflict, true
	case errors.Is(err, workstate.ErrUnknownWork):
		return workstate.TimerFailureWorkUnavailable, true
	}
	if _, refusal := workstate.RefusalCode(err); refusal || errors.Is(err, work.ErrInvalid) {
		return workstate.TimerFailureWorkUnavailable, true
	}
	return "", false
}
