package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type assistantSteer struct {
	intent      []byte
	input       []byte
	fingerprint string
	disposition string
	receipt     []byte
}

func readAssistantSteer(ctx context.Context, tx *sql.Tx, workID, inputID string) (assistantSteer, error) {
	var saved assistantSteer
	err := tx.QueryRowContext(ctx, `SELECT intent, input, command_digest, disposition, receipt
		FROM assistant_steers WHERE work_id = ? AND input_id = ?`, workID, inputID).
		Scan(&saved.intent, &saved.input, &saved.fingerprint, &saved.disposition, &saved.receipt)
	return saved, err
}

// ReserveAssistantSteer freezes the next input before a broker I/O call. An already finalized turn must use a later turn.
func (s *Store) ReserveAssistantSteer(ctx context.Context, input workbridgev1.WorkInput, intent workleasev1.SteerIntent, fingerprint string) error {
	if wire.CheckVersion(input.V) != nil || input.Validate() != nil || input.Gap != nil || fingerprint == "" ||
		wire.CheckVersion(intent.V) != nil || intent.ValidateForLocalVersion(workleasev1.LocalInputVersion) != nil || input.Scope != intent.Scope || input.Origin != intent.Input ||
		input.ItemID == "" || input.ItemID != intent.Context.ItemID {
		return workleasev1.ErrInvalid
	}
	inputBody, err := json.Marshal(input)
	if err != nil {
		return err
	}
	intentBody, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		saved, err := readAssistantSteer(ctx, tx, input.Scope.WorkID, input.Origin.InputID)
		if err == nil {
			if !bytes.Equal(saved.input, inputBody) || !bytes.Equal(saved.intent, intentBody) || saved.fingerprint != fingerprint {
				return ErrAssistantConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := verifySteerReservation(ctx, tx, input, intent); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO assistant_steers(work_id, execution_id, input_id, work_seq, intent, input, command_digest)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, input.Scope.WorkID, intent.ExecutionRequestID, input.Origin.InputID,
			input.Origin.WorkSeq, intentBody, inputBody, fingerprint)
		return err
	})
}

func verifySteerReservation(ctx context.Context, tx *sql.Tx, input workbridgev1.WorkInput, intent workleasev1.SteerIntent) error {
	a, err := readAssistantAttempt(ctx, tx, intent.ExecutionRequestID)
	if err != nil {
		return err
	}
	scope, err := readAssistantScope(ctx, tx, input.Scope.WorkID)
	if err != nil {
		return err
	}
	if a.start.Attempt != intent.Attempt || !sameAssistantJSON(a.start.Context, intent.Context) || scope.body != intent.Scope ||
		scope.stopEpoch != a.start.StopEpoch || scope.cursor+1 != input.Origin.WorkSeq || a.revision != intent.InputSetRevision ||
		a.nativeID != intent.NativeTurnID || a.host == nil || a.host.Stage != workleasev1.Running ||
		a.host.Intent == nil || a.host.Intent.WriterGeneration != intent.WriteGeneration {
		return ErrAssistantScope
	}
	if a.finalKey != nil || a.terminal != nil || len(a.inputs) >= workleasev1.MaxBatch {
		return ErrAssistantOrder
	}
	return assistantAttemptUncancelled(ctx, tx, a.start)
}

func assistantAttemptUncancelled(ctx context.Context, tx *sql.Tx, start workleasev1.StartRequest) error {
	var cancelled bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_fences WHERE work_id = ? AND execution_id = ?)`,
		start.Scope.WorkID, start.ExecutionRequestID).Scan(&cancelled); err != nil {
		return err
	}
	if cancelled {
		return ErrAssistantScope
	}
	return nil
}

// ObserveAssistantSteer commits verified consumption and its domain transition together.
// A known zero write leaves the cursor for the ordinary next-turn intake.
func (s *Store) ObserveAssistantSteer(ctx context.Context, intent workleasev1.SteerIntent, receipt workleasev1.SteerReceipt, transition workstate.Transition) (workbridgev1.WorkInputAck, error) {
	if wire.CheckVersion(intent.V) != nil || !receipt.Matches(intent) {
		return workbridgev1.WorkInputAck{}, workleasev1.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workbridgev1.WorkInputAck{}, err
	}
	defer func() { _ = tx.Rollback() }()
	ack, change, err := s.recordSteerReceipt(ctx, tx, intent, receipt, transition)
	if err != nil {
		return workbridgev1.WorkInputAck{}, err
	}
	if err := s.commitWork(tx, change); err != nil {
		return workbridgev1.WorkInputAck{}, err
	}
	return ack, nil
}

func (s *Store) recordSteerReceipt(ctx context.Context, tx *sql.Tx, intent workleasev1.SteerIntent, receipt workleasev1.SteerReceipt, transition workstate.Transition) (workbridgev1.WorkInputAck, workChange, error) {
	saved, err := readAssistantSteer(ctx, tx, intent.Scope.WorkID, intent.Input.InputID)
	if err != nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, err
	}
	var fromJournal workleasev1.SteerIntent
	var input workbridgev1.WorkInput
	if json.Unmarshal(saved.intent, &fromJournal) != nil || !sameAssistantJSON(fromJournal, intent) ||
		json.Unmarshal(saved.input, &input) != nil || input.Validate() != nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, ErrAssistantConflict
	}
	ack := workbridgev1.WorkInputAck{Header: wire.V1(), Scope: input.Scope, InputID: input.Origin.InputID, WorkSeq: input.Origin.WorkSeq, Digest: input.Digest}
	replay, err := checkSteerRevision(saved, intent, receipt)
	if err != nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, err
	}
	if replay {
		if saved.disposition == "steered" || saved.disposition == "continued" {
			return ack, noWorkChange, nil
		}
		return workbridgev1.WorkInputAck{}, noWorkChange, nil
	}
	disposition := steerDisposition(receipt.Outcome)
	rawReceipt, err := json.Marshal(receipt)
	if err != nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE assistant_steers SET receipt = ?, disposition = ? WHERE work_id = ? AND input_id = ?`,
		rawReceipt, disposition, input.Scope.WorkID, input.Origin.InputID); err != nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, err
	}
	if disposition != "steered" && disposition != "continued" {
		return workbridgev1.WorkInputAck{}, noWorkChange, nil
	}
	if transition == nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, workleasev1.ErrInvalid
	}
	result, err := s.recordAssistantInput(ctx, tx, input, saved.input, saved.fingerprint, transition)
	if err != nil || !result.receipt.Applied {
		return workbridgev1.WorkInputAck{}, noWorkChange, errors.Join(err, result.refusal, ErrAssistantConflict)
	}
	a, err := readAssistantAttempt(ctx, tx, intent.ExecutionRequestID)
	if err != nil || a.revision != intent.InputSetRevision {
		return workbridgev1.WorkInputAck{}, noWorkChange, errors.Join(err, ErrAssistantConflict)
	}
	rawInputs, err := json.Marshal(append(a.inputs, input.Origin))
	if err != nil {
		return workbridgev1.WorkInputAck{}, noWorkChange, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE assistant_attempts SET input_set = ?, input_revision = input_revision + 1 WHERE execution_id = ?`,
		rawInputs, intent.ExecutionRequestID)
	return ack, result.change, err
}

func checkSteerRevision(saved assistantSteer, intent workleasev1.SteerIntent, receipt workleasev1.SteerReceipt) (bool, error) {
	if len(saved.receipt) == 0 {
		return false, nil
	}
	var previous workleasev1.SteerReceipt
	if json.Unmarshal(saved.receipt, &previous) != nil || !previous.Matches(intent) {
		return false, ErrAssistantConflict
	}
	if sameAssistantJSON(previous, receipt) {
		return true, nil
	}
	if saved.disposition != "pending" || receipt.Revision <= previous.Revision {
		return false, ErrAssistantConflict
	}
	return false, nil
}

func steerDisposition(outcome workleasev1.SteerOutcome) string {
	switch outcome {
	case workleasev1.SteeredInTurn:
		return "steered"
	case workleasev1.ContinuedAfterBoundary:
		return "continued"
	case workleasev1.NotWritten:
		return "next_turn"
	default:
		return "pending"
	}
}
