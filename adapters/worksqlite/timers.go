package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const (
	timerSelectColumns = `work_id, owner_id, event_id, due_sec, due_nano, text, status, attempts, retry_sec, retry_nano, failure_code`
	timerRetryBase     = time.Second
)

var _ workstate.TimerRepository = (*Store)(nil)

type timerRow struct {
	workID      string
	ownerID     string
	eventID     string
	dueSec      int64
	dueNano     int
	text        string
	status      string
	attempts    int
	retrySec    int64
	retryNano   int
	failureCode string
}

func (r timerRow) record() workstate.TimerRecord {
	retryAt := time.Time{}
	if r.retrySec != 0 || r.retryNano != 0 {
		retryAt = time.Unix(r.retrySec, int64(r.retryNano)).UTC()
	}
	return workstate.TimerRecord{
		WorkID: r.workID, OwnerID: r.ownerID, EventID: r.eventID,
		DueAt: time.Unix(r.dueSec, int64(r.dueNano)).UTC(), Text: r.text,
		Status: r.status, Attempts: r.attempts,
		RetryAt: retryAt, FailureCode: r.failureCode,
	}
}

func scanTimer(row interface{ Scan(...any) error }) (timerRow, error) {
	var r timerRow
	err := row.Scan(&r.workID, &r.ownerID, &r.eventID, &r.dueSec, &r.dueNano, &r.text,
		&r.status, &r.attempts, &r.retrySec, &r.retryNano, &r.failureCode)
	return r, err
}

// ScheduleTimer inserts a timer for a registered work. The owner and active-budget check are read under the same immediate
// transaction as the insert. An exact replay of the same event id, due time and text returns the earlier timer.
func (s *Store) ScheduleTimer(ctx context.Context, workID, eventID, text string, dueAt, now time.Time) (workstate.TimerRecord, error) {
	if workID == "" || eventID == "" || text == "" || len(text) > workstate.TimerTextMaxBytes {
		return workstate.TimerRecord{}, errors.New("worksqlite: timer work, event id and bounded text are required")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("begin timer schedule: %w", err)
	}
	rollback := func(cause error) (workstate.TimerRecord, error) {
		return workstate.TimerRecord{}, rollbackAfter(tx, cause)
	}
	var ownerID string
	if err := tx.QueryRowContext(ctx, `SELECT owner_id FROM works WHERE id = ?`, workID).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return rollback(workstate.ErrUnknownWork)
		}
		return rollback(fmt.Errorf("read timer work owner: %w", err))
	}
	previous, err := scanTimer(tx.QueryRowContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers WHERE work_id = ? AND event_id = ?`, workID, eventID))
	if err == nil {
		record := previous.record()
		if record.OwnerID != ownerID || !record.DueAt.Equal(dueAt) || record.Text != text {
			return rollback(workstate.ErrFingerprintMismatch)
		}
		if err := tx.Rollback(); err != nil {
			return workstate.TimerRecord{}, fmt.Errorf("finish timer replay: %w", err)
		}
		return record, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return rollback(fmt.Errorf("read timer replay: %w", err))
	}
	if !dueAt.After(now) {
		return rollback(workstate.ErrTimerNotFuture)
	}
	if err := checkLocalScheduleBudget(ctx, tx, ownerID, now.UnixMilli()); err != nil {
		return rollback(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO duty_timers
		(work_id, owner_id, event_id, due_sec, due_nano, text, status, attempts, retry_sec, retry_nano, failure_code)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 0, '')`, workID, ownerID, eventID, dueAt.Unix(), dueAt.Nanosecond(),
		text, workstate.TimerStatusPending); err != nil {
		return rollback(fmt.Errorf("insert timer: %w", err))
	}
	if err := tx.Commit(); err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("commit timer schedule: %w", err)
	}
	return workstate.TimerRecord{
		WorkID: workID, OwnerID: ownerID, EventID: eventID, DueAt: dueAt.UTC(), Text: text,
		Status: workstate.TimerStatusPending,
	}, nil
}

// ActiveTimers returns the active timers of a registered work in due order. The owner budget bounds this list to 16 rows.
func (s *Store) ActiveTimers(ctx context.Context, workID string) ([]workstate.TimerRecord, error) {
	if err := requireTimerWork(ctx, s.db, workID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers
		WHERE work_id = ? AND status IN (?, ?) ORDER BY due_sec, due_nano, event_id`,
		workID, workstate.TimerStatusPending, workstate.TimerStatusDispatching)
	if err != nil {
		return nil, fmt.Errorf("list active timers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	timers := make([]workstate.TimerRecord, 0)
	for rows.Next() {
		row, err := scanTimer(rows)
		if err != nil {
			return nil, fmt.Errorf("read active timer: %w", err)
		}
		timers = append(timers, row.record())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read active timers: %w", err)
	}
	return timers, nil
}

// Timer returns a timer, including its terminal state, or ErrTimerNotFound.
func (s *Store) Timer(ctx context.Context, workID, eventID string) (workstate.TimerRecord, error) {
	if err := requireTimerWork(ctx, s.db, workID); err != nil {
		return workstate.TimerRecord{}, err
	}
	row, err := scanTimer(s.db.QueryRowContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers WHERE work_id = ? AND event_id = ?`, workID, eventID))
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.TimerRecord{}, workstate.ErrTimerNotFound
	}
	if err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("read timer: %w", err)
	}
	return row.record(), nil
}

// CancelTimer cancels a pending timer. It cannot race a dispatch claim because both operations start immediate transactions.
func (s *Store) CancelTimer(ctx context.Context, workID, eventID string) (workstate.TimerRecord, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("begin timer cancellation: %w", err)
	}
	rollback := func(cause error) (workstate.TimerRecord, error) {
		return workstate.TimerRecord{}, rollbackAfter(tx, cause)
	}
	if err := requireTimerWork(ctx, tx, workID); err != nil {
		return rollback(err)
	}
	row, err := scanTimer(tx.QueryRowContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers WHERE work_id = ? AND event_id = ?`, workID, eventID))
	if errors.Is(err, sql.ErrNoRows) {
		return rollback(workstate.ErrTimerNotFound)
	}
	if err != nil {
		return rollback(fmt.Errorf("read timer before cancellation: %w", err))
	}
	record := row.record()
	if record.Status == workstate.TimerStatusCancelled {
		if err := tx.Rollback(); err != nil {
			return workstate.TimerRecord{}, fmt.Errorf("finish timer cancellation replay: %w", err)
		}
		return record, nil
	}
	if record.Status != workstate.TimerStatusPending {
		return rollback(workstate.ErrTimerNotCancelable)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE duty_timers SET status = ? WHERE work_id = ? AND event_id = ? AND status = ?`,
		workstate.TimerStatusCancelled, workID, eventID, workstate.TimerStatusPending); err != nil {
		return rollback(fmt.Errorf("cancel timer: %w", err))
	}
	record.Status = workstate.TimerStatusCancelled
	if err := tx.Commit(); err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("commit timer cancellation: %w", err)
	}
	return record, nil
}

// ClaimDueTimers persists a bounded batch of due timer attempts before returning them to the dispatcher. A fresh final attempt remains
// executable; a later claim at the cap is returned for exact receipt reconciliation without another execution.
func (s *Store) ClaimDueTimers(ctx context.Context, now time.Time, limit int) ([]workstate.TimerRecord, error) {
	if limit <= 0 || limit > workstate.TimerEvaluationBatchLimit {
		return nil, fmt.Errorf("worksqlite: timer batch limit must be from 1 to %d", workstate.TimerEvaluationBatchLimit)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, fmt.Errorf("begin timer dispatch claim: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers
		WHERE (status = ? AND (due_sec < ? OR (due_sec = ? AND due_nano <= ?)))
		   OR (status = ? AND (retry_sec < ? OR (retry_sec = ? AND retry_nano <= ?)))
		ORDER BY due_sec, due_nano, work_id, event_id LIMIT ?`,
		workstate.TimerStatusPending, now.Unix(), now.Unix(), now.Nanosecond(),
		workstate.TimerStatusDispatching, now.Unix(), now.Unix(), now.Nanosecond(), limit)
	if err != nil {
		return nil, rollbackAfter(tx, fmt.Errorf("select due timers: %w", err))
	}
	selected, err := readDueTimerRows(rows, limit)
	if err != nil {
		return nil, rollbackAfter(tx, err)
	}
	claimed := make([]workstate.TimerRecord, 0, len(selected))
	for _, row := range selected {
		if row.attempts >= workstate.TimerDeliveryMaxAttempts {
			record := row.record()
			record.SettlementOnly = true
			claimed = append(claimed, record)
			continue
		}
		attempt := row.attempts + 1
		delay := timerRetryBase << (attempt - 1)
		retryAt := now.Add(delay).UTC()
		result, err := tx.ExecContext(ctx, `UPDATE duty_timers SET status = ?, attempts = ?, retry_sec = ?, retry_nano = ?
			WHERE work_id = ? AND event_id = ? AND status = ? AND attempts = ?`,
			workstate.TimerStatusDispatching, attempt, retryAt.Unix(), retryAt.Nanosecond(), row.workID, row.eventID, row.status, row.attempts)
		if err != nil {
			return nil, rollbackAfter(tx, fmt.Errorf("claim timer: %w", err))
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return nil, rollbackAfter(tx, fmt.Errorf("count claimed timer rows: %w", err))
		}
		if changed != 1 {
			return nil, rollbackAfter(tx, fmt.Errorf("claim timer changed %d rows", changed))
		}
		row.status, row.attempts = workstate.TimerStatusDispatching, attempt
		row.retrySec, row.retryNano = retryAt.Unix(), retryAt.Nanosecond()
		claimed = append(claimed, row.record())
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit timer dispatch claim: %w", err)
	}
	return claimed, nil
}

// SettleExhaustedTimer reconciles a capped dispatch with the durable duty receipt before choosing a terminal status. It reads the receipt and
// updates the timer in one transaction, so a commit whose answer was lost cannot be mislabeled attempts_exhausted.
func (s *Store) SettleExhaustedTimer(ctx context.Context, timer workstate.TimerRecord, fingerprint string) (workstate.TimerRecord, error) {
	if !timer.SettlementOnly {
		return workstate.TimerRecord{}, errors.New("worksqlite: timer claim is not settlement-only")
	}
	if fingerprint == "" {
		return workstate.TimerRecord{}, errors.New("worksqlite: exhausted timer needs its duty fingerprint")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("begin exhausted timer settlement: %w", err)
	}
	rollback := func(cause error) (workstate.TimerRecord, error) {
		return workstate.TimerRecord{}, rollbackAfter(tx, cause)
	}
	row, err := scanTimer(tx.QueryRowContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers WHERE work_id = ? AND event_id = ?`, timer.WorkID, timer.EventID))
	if errors.Is(err, sql.ErrNoRows) {
		return rollback(workstate.ErrTimerNotFound)
	}
	if err != nil {
		return rollback(fmt.Errorf("read exhausted timer: %w", err))
	}
	current := row.record()
	if current.Status == workstate.TimerStatusDelivered || current.Status == workstate.TimerStatusFailed {
		if err := tx.Rollback(); err != nil {
			return workstate.TimerRecord{}, fmt.Errorf("finish exhausted timer replay: %w", err)
		}
		return current, nil
	}
	if current.Status != workstate.TimerStatusDispatching || current.Attempts != workstate.TimerDeliveryMaxAttempts ||
		current.Attempts != timer.Attempts || current.OwnerID != timer.OwnerID || !current.DueAt.Equal(timer.DueAt) || current.Text != timer.Text {
		return rollback(fmt.Errorf("worksqlite: timer %q was no longer the exhausted dispatch", timer.EventID))
	}
	receipt, found, err := readReceipt(ctx, tx, timer.WorkID, workstate.TimerDutyCommandPrefix+timer.EventID)
	if err != nil {
		return rollback(fmt.Errorf("read exhausted timer duty receipt: %w", err))
	}
	status, failureCode := workstate.TimerStatusFailed, workstate.TimerFailureAttemptsExhausted
	if found {
		switch {
		case receipt.Fingerprint != fingerprint:
			failureCode = workstate.TimerFailureEventConflict
		case receipt.Applied:
			status, failureCode = workstate.TimerStatusDelivered, ""
		default:
			failureCode = workstate.TimerFailureWorkUnavailable
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE duty_timers SET status = ?, failure_code = ?
		WHERE work_id = ? AND event_id = ? AND status = ? AND attempts = ?`,
		status, failureCode, timer.WorkID, timer.EventID, workstate.TimerStatusDispatching, workstate.TimerDeliveryMaxAttempts)
	if err != nil {
		return rollback(fmt.Errorf("settle exhausted timer: %w", err))
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return rollback(fmt.Errorf("count settled exhausted timers: %w", err))
	}
	if changed != 1 {
		return rollback(fmt.Errorf("worksqlite: exhausted timer %q changed %d rows", timer.EventID, changed))
	}
	if err := tx.Commit(); err != nil {
		return workstate.TimerRecord{}, fmt.Errorf("commit exhausted timer settlement: %w", err)
	}
	current.Status, current.FailureCode = status, failureCode
	return current, nil
}

func readDueTimerRows(rows *sql.Rows, limit int) (selected []timerRow, err error) {
	defer func() {
		if closeErr := rows.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close due timers: %w", closeErr)
		}
	}()
	selected = make([]timerRow, 0, limit)
	for rows.Next() {
		row, scanErr := scanTimer(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("read due timer: %w", scanErr)
		}
		selected = append(selected, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read due timers: %w", err)
	}
	return selected, nil
}

// CompleteTimer marks the claimed timer delivered. The attempt comparison keeps an old dispatcher from settling a newer claim.
func (s *Store) CompleteTimer(ctx context.Context, timer workstate.TimerRecord) error {
	return s.settleTimer(ctx, timer, workstate.TimerStatusDelivered, "")
}

// FailTimer marks a claimed timer failed with a stable code, such as no_duty_slot or attempts_exhausted.
func (s *Store) FailTimer(ctx context.Context, timer workstate.TimerRecord, failureCode string) error {
	switch failureCode {
	case workstate.TimerFailureAttemptsExhausted, workstate.TimerFailureNoDutySlot, workstate.TimerFailureEventConflict, workstate.TimerFailureWorkUnavailable:
	default:
		return errors.New("worksqlite: timer failure code is unknown")
	}
	return s.settleTimer(ctx, timer, workstate.TimerStatusFailed, failureCode)
}

func (s *Store) settleTimer(ctx context.Context, timer workstate.TimerRecord, status, failureCode string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE duty_timers SET status = ?, failure_code = ?
		WHERE work_id = ? AND event_id = ? AND status = ? AND attempts = ?`,
		status, failureCode, timer.WorkID, timer.EventID, workstate.TimerStatusDispatching, timer.Attempts)
	if err != nil {
		return fmt.Errorf("settle duty timer: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count settled timer rows: %w", err)
	}
	if changed == 1 {
		return nil
	}
	current, err := scanTimer(s.db.QueryRowContext(ctx, `SELECT `+timerSelectColumns+` FROM duty_timers WHERE work_id = ? AND event_id = ?`, timer.WorkID, timer.EventID))
	if err != nil {
		return fmt.Errorf("read timer after settlement: %w", err)
	}
	if current.status == status && current.attempts == timer.Attempts && current.failureCode == failureCode {
		return nil
	}
	return fmt.Errorf("worksqlite: timer %q was no longer the claimed attempt", timer.EventID)
}

func requireTimerWork(ctx context.Context, q querier, workID string) error {
	var exists int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM works WHERE id = ?`, workID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.ErrUnknownWork
	}
	if err != nil {
		return fmt.Errorf("check timer work: %w", err)
	}
	return nil
}
