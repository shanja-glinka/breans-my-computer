package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// step is what one command leaves to Apply: the receipt and the state to return,
// the refusal to return as an error, and whether the transaction must be committed.
type step struct {
	receipt workstate.Receipt
	state   work.State
	refusal error
	write   bool
	// change records a journal or outbox write to publish after commit.
	change workChange
}

// Apply runs fn on the current state of the work in one write transaction that
// starts with BEGIN IMMEDIATE, so two applies of one work never interleave. A stored
// receipt with the same fingerprint is returned with Replayed set and fn is not
// called; another fingerprint returns [workstate.ErrFingerprintMismatch]. A domain
// refusal of fn is stored as a refusal receipt for a registered work and returned as
// an error that matches the refusal sentinel. An infrastructure error or a cancelled
// context rolls the transaction back, and the returned state is the state after the
// call. The transition runs while the transaction holds the only connection of the
// store, so it must not call the store itself.
func (s *Store) Apply(ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	return s.apply(ctx, workID, commandID, fingerprint, fn, nil)
}

// apply is Apply with an optional folder step that runs in the transaction of a new command.
func (s *Store) apply(ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition, hook *folderHook) (workstate.Receipt, work.State, error) {
	return s.applyWithHook(ctx, workID, commandID, fingerprint, fn, hook, nil)
}

// applyWithHook is Apply with a transaction callback that writes extra metadata after the domain state and ordinary
// command receipt have been written, before the same transaction commits.
func (s *Store) applyWithHook(
	ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition, hook *folderHook,
	after func(context.Context, *sql.Tx, step) error,
) (workstate.Receipt, work.State, error) {
	return s.applyTx(ctx, workID, commandID, fingerprint, fn, hook, after, nil)
}

// applyTx is applyWithHook with a read that runs in the transaction before the transition, such as the claims of the local lane
// a schedule passes over (ApplyHeld).
func (s *Store) applyTx(
	ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition, hook *folderHook,
	after func(context.Context, *sql.Tx, step) error, before func(context.Context, *sql.Tx) error,
) (workstate.Receipt, work.State, error) {
	if workID == "" || commandID == "" {
		return workstate.Receipt{}, work.State{}, errors.New("worksqlite: work and command ids are required")
	}
	if fn == nil {
		return workstate.Receipt{}, work.State{}, errors.New("worksqlite: transition is nil")
	}
	if err := ctx.Err(); err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.Receipt{}, work.State{}, fmt.Errorf("begin work command: %w", err)
	}
	var result step
	if before != nil {
		err = before(ctx, tx)
	}
	if err == nil {
		result, err = s.applyInTx(ctx, tx, workID, commandID, fingerprint, fn, hook, after)
	}
	if err == nil && result.write {
		// A cancelled context writes nothing, even when the command itself was valid.
		err = ctx.Err()
	}
	if err == nil && result.write {
		err = s.commitWithResultGuard(ctx, tx, workID, result.change)
		if err == nil {
			return result.receipt, result.state, result.refusal
		}
		err = fmt.Errorf("commit work command: %w", err)
	}
	if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
		return workstate.Receipt{}, work.State{}, errors.Join(err, fmt.Errorf("roll back work command: %w", rollbackErr))
	}
	if err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	return result.receipt, result.state, result.refusal
}

// commitWithResultGuard checks the attempt's binding in the write transaction and holds the observation lock through commit.
func (s *Store) commitWithResultGuard(ctx context.Context, tx *sql.Tx, workID string, change workChange) error {
	guard, ok := workstate.ResultCommitGuardFrom(ctx)
	if !ok {
		return s.commitWork(tx, change)
	}
	if err := commitGuardedResult(ctx, tx, workID, guard); err != nil {
		return err
	}
	if change != noWorkChange {
		s.subMu.Lock()
		defer s.subMu.Unlock()
		wakeWorkConsumers(s.subs)
		if change == journalChange {
			wakeWorkConsumers(s.pushSubs)
		}
	}
	return nil
}

func commitGuardedResult(ctx context.Context, tx *sql.Tx, workID string, guard workstate.ResultCommitGuard) error {
	if guard.ExecutionRequestID == "" || guard.LockCurrent == nil {
		return errors.New("worksqlite: incomplete result commit guard")
	}
	unlock := guard.LockCurrent()
	if unlock == nil {
		return workstate.ErrSupersededResult
	}
	defer unlock()
	if guard.RunID != "" {
		var runID string
		err := tx.QueryRowContext(ctx, `SELECT run_id FROM attempts WHERE work_id = ? AND execution_request_id = ?`, workID, guard.ExecutionRequestID).Scan(&runID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read result attempt binding: %w", err)
		}
		if runID != guard.RunID {
			return workstate.ErrSupersededResult
		}
	}
	return tx.Commit()
}

// applyInTx reads the receipt and the state, runs fn when the command is new and
// returns what Apply must write and return. An error here is an infrastructure or
// contract failure, and nothing of the command may be kept.
func (s *Store) applyInTx(
	ctx context.Context, tx *sql.Tx, workID, commandID, fingerprint string, fn workstate.Transition, hook *folderHook,
	after func(context.Context, *sql.Tx, step) error,
) (step, error) {
	stored, found, err := readReceipt(ctx, tx, workID, commandID)
	if err != nil {
		return step{}, err
	}
	current, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return step{}, err
	}
	if found {
		return replayStep(stored, fingerprint, current, registered)
	}
	if err := readProjectConditions(ctx, tx, current); err != nil {
		return step{}, err
	}
	next, events, outgoing, runErr := fn(current)
	if runErr != nil {
		return s.refusalStep(ctx, tx, workID, commandID, fingerprint, current, registered, runErr)
	}
	if err := ctx.Err(); err != nil {
		return step{}, err
	}
	if err := checkNext(workID, current, next, events, outgoing); err != nil {
		return step{}, err
	}
	var payload []byte
	if len(events) > 0 {
		// A change too large for one event, or beyond a list or dependency bound of Core, is refused as invalid, so the
		// refusal is stored and the same command gets it again, instead of failing the store on every delivery.
		raw, err := encodeChanges(changedPayload(current, registered, next))
		if err != nil {
			return s.refusalStep(ctx, tx, workID, commandID, fingerprint, current, registered, fmt.Errorf("%w: %w", work.ErrInvalid, err))
		}
		payload = raw
	}
	if hook != nil {
		if err := hook.run(ctx, tx, workID); err != nil {
			return step{}, err
		}
	}
	now := s.clock.Now()
	change, err := writeCommand(ctx, tx, workID, current, registered, next, events, outgoing, payload, now)
	if err != nil {
		return step{}, err
	}
	receipt := workstate.Receipt{
		WorkID:      workID,
		CommandID:   commandID,
		Fingerprint: fingerprint,
		Applied:     true,
		At:          now,
	}
	if n := len(events); n > 0 {
		receipt.FirstSeq = events[0].Seq
		receipt.LastSeq = events[n-1].Seq
	}
	if err := insertReceipt(ctx, tx, receipt); err != nil {
		return step{}, err
	}
	result := step{receipt: receipt, state: next, write: true, change: change}
	if after != nil {
		if err := after(ctx, tx, result); err != nil {
			return step{}, err
		}
	}
	return result, nil
}

// replayStep answers a command that already has a receipt: the same fingerprint gets
// the stored answer and the current state, another fingerprint is a mismatch.
func replayStep(stored workstate.Receipt, fingerprint string, current work.State, registered bool) (step, error) {
	if stored.Fingerprint != fingerprint {
		return step{}, workstate.ErrFingerprintMismatch
	}
	if !registered {
		return step{}, fmt.Errorf("worksqlite: command %q has a receipt for unregistered work %q", stored.CommandID, stored.WorkID)
	}
	stored.Replayed = true
	if stored.Applied {
		return step{receipt: stored, state: current}, nil
	}
	refused := refusalError(stored.Refusal)
	if refused == nil {
		return step{}, fmt.Errorf("worksqlite: stored refusal %q is unknown", stored.Refusal)
	}
	return step{receipt: stored, state: current, refusal: refused}, nil
}

// refusalStep answers a domain refusal of fn. For a registered work the refusal is
// stored and committed; for an unregistered work nothing is stored, so a retry after
// the registration runs fn again. An error that is not a domain refusal is returned
// as an infrastructure error.
func (s *Store) refusalStep(ctx context.Context, tx *sql.Tx, workID, commandID, fingerprint string, current work.State, registered bool, runErr error) (step, error) {
	code, ok := workstate.RefusalCode(runErr)
	if !ok {
		return step{}, fmt.Errorf("work transition: %w", runErr)
	}
	if err := ctx.Err(); err != nil {
		return step{}, err
	}
	refused := refusalError(code)
	if refused == nil {
		return step{}, fmt.Errorf("worksqlite: refusal code %q has no error", code)
	}
	receipt := workstate.Receipt{
		WorkID:      workID,
		CommandID:   commandID,
		Fingerprint: fingerprint,
		Refusal:     code,
		At:          s.clock.Now(),
	}
	if !registered {
		return step{receipt: receipt, refusal: refused}, nil
	}
	if err := insertReceipt(ctx, tx, receipt); err != nil {
		return step{}, err
	}
	return step{receipt: receipt, state: current, refusal: refused, write: true}, nil
}

// refusalError returns the error a refusal code is reported as, wrapped so that
// errors.Is matches the domain sentinel, or nil for a code the store does not know.
func refusalError(code string) error {
	refused := workstate.RefusalError(code)
	if refused == nil {
		return nil
	}
	return fmt.Errorf("work command refused: %w", refused)
}

// checkNext rejects a transition result that does not fit the store: another work,
// an item or an outgoing request of another work, or journal events that are not
// consecutive from the
// state. The store keeps the sequence the transition chose and never renumbers it.
func checkNext(workID string, prev, next work.State, events []work.Event, outgoing []work.Outgoing) error {
	for _, o := range outgoing {
		if o.WorkID != workID {
			return fmt.Errorf("worksqlite: outgoing request %q belongs to work %q, not %q", o.ExecutionRequestID, o.WorkID, workID)
		}
	}
	if next.Work.ID != workID {
		return fmt.Errorf("worksqlite: transition returned work %q for %q", next.Work.ID, workID)
	}
	for _, it := range next.Items {
		if it.WorkID != workID {
			return fmt.Errorf("worksqlite: item %q belongs to work %q, not %q", it.ID, it.WorkID, workID)
		}
	}
	if next.NextSeq < prev.NextSeq {
		return fmt.Errorf("worksqlite: journal sequence moved back from %d to %d", prev.NextSeq, next.NextSeq)
	}
	if len(events) == 0 {
		return nil
	}
	first := events[0].Seq
	if first < 1 || first < prev.NextSeq {
		return fmt.Errorf("worksqlite: first event seq %d is below the next sequence %d", first, prev.NextSeq)
	}
	for i, ev := range events {
		if want := first + int64(i); ev.Seq != want {
			return fmt.Errorf("worksqlite: event %d has seq %d, want %d", i, ev.Seq, want)
		}
	}
	if want := first + int64(len(events)); next.NextSeq != want {
		return fmt.Errorf("worksqlite: next sequence is %d, want %d", next.NextSeq, want)
	}
	return nil
}
