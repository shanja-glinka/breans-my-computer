package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AssistantFenceIntent identifies the committed local Work stop or attempt cancellation.
type AssistantFenceIntent struct {
	OperationID string
	Epoch       int64
}

// ReadAssistantFence retrieves the exact stop or cancel intent before the caller builds its wire fence.
func (s *Store) ReadAssistantFence(ctx context.Context, workID, executionID string) (AssistantFenceIntent, error) {
	var intent AssistantFenceIntent
	err := s.db.QueryRowContext(ctx, `SELECT operation_id, epoch FROM assistant_fences WHERE work_id = ? AND execution_id = ?
		ORDER BY epoch DESC LIMIT 1`, workID, executionID).Scan(&intent.OperationID, &intent.Epoch)
	return intent, err
}

func beginAssistantFences(ctx context.Context, tx *sql.Tx, prev, next work.State, outgoing []work.Outgoing) error {
	if !prev.Stopped() && next.Stopped() {
		if err := beginAssistantStop(ctx, tx, next.Work.ID); err != nil {
			return err
		}
	}
	for _, request := range outgoing {
		if request.Kind != work.OutgoingCancel {
			continue
		}
		if err := beginAssistantCancel(ctx, tx, next.Work.ID, request.ExecutionRequestID, request.Generation); err != nil {
			return err
		}
	}
	return nil
}

func beginAssistantStop(ctx context.Context, tx *sql.Tx, workID string) error {
	var epoch int64
	err := tx.QueryRowContext(ctx, `UPDATE assistant_work SET stop_epoch = stop_epoch + 1 WHERE work_id = ?
		RETURNING stop_epoch`, workID).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO assistant_fences(work_id, execution_id, operation_id, epoch)
		VALUES (?, '', ?, ?)`, workID, assistantFenceID(workID, "", epoch), epoch)
	return err
}

func beginAssistantCancel(ctx context.Context, tx *sql.Tx, workID, executionID string, epoch int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO assistant_fences(work_id, execution_id, operation_id, epoch)
		SELECT work_id, execution_id, ?, ? FROM assistant_attempts WHERE work_id = ? AND execution_id = ?
		ON CONFLICT(work_id, execution_id, epoch) DO NOTHING`, assistantFenceID(workID, executionID, epoch), epoch, workID, executionID)
	return err
}

func assistantFenceID(workID, executionID string, epoch int64) string {
	return workleasev1.Digest([]byte(workID + "\x00" + executionID + "\x00" + strconv.FormatInt(epoch, 10)))
}

// SaveAssistantStopFence freezes the exact broker request for the committed local stop.
func (s *Store) SaveAssistantStopFence(ctx context.Context, stop workleasev1.StopFence) error {
	if wire.CheckVersion(stop.V) != nil || stop.Validate() != nil {
		return workleasev1.ErrInvalid
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		if err := checkStoredFenceScope(ctx, tx, stop.Scope, "", stop.NewGeneration); err != nil {
			return err
		}
		raw, err := json.Marshal(stop)
		if err != nil {
			return err
		}
		return saveFenceBody(ctx, tx, stop.Scope.WorkID, "", stop.NewGeneration, stop.OperationID, raw, true)
	})
}

// SaveAssistantCancelFence freezes the exact Broker cancel for the committed local attempt cancel.
func (s *Store) SaveAssistantCancelFence(ctx context.Context, cancel workleasev1.CancelRequest) error {
	if wire.CheckVersion(cancel.V) != nil || cancel.Validate() != nil {
		return workleasev1.ErrInvalid
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		a, err := readAssistantAttempt(ctx, tx, cancel.ExecutionRequestID)
		if err != nil || a.start.Attempt != cancel.Attempt {
			return errors.Join(err, ErrAssistantScope)
		}
		raw, err := json.Marshal(cancel)
		if err != nil {
			return err
		}
		return saveFenceBody(ctx, tx, cancel.Scope.WorkID, cancel.ExecutionRequestID, cancel.CancelEpoch, cancel.OperationID, raw, true)
	})
}

// SaveAssistantPublicationFence freezes the visibility-side request for the same durable intent.
func (s *Store) SaveAssistantPublicationFence(ctx context.Context, fence workconvv1.PublicationFenceV1) error {
	if wire.CheckVersion(fence.V) != nil || fence.Validate() != nil {
		return workleasev1.ErrInvalid
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		executionID, epoch := fenceAddress(fence)
		if err := checkStoredFenceScope(ctx, tx, fence.Scope, executionID, fence.StopEpoch); err != nil {
			return err
		}
		raw, err := json.Marshal(fence)
		if err != nil {
			return err
		}
		return saveFenceBody(ctx, tx, fence.Scope.WorkID, executionID, epoch, fence.OperationID, raw, false)
	})
}

func checkStoredFenceScope(ctx context.Context, tx *sql.Tx, scope workleasev1.WorkScope, executionID string, stopEpoch int64) error {
	if executionID != "" {
		a, err := readAssistantAttempt(ctx, tx, executionID)
		if err != nil || a.start.Scope != scope || a.start.StopEpoch != stopEpoch {
			return errors.Join(err, ErrAssistantScope)
		}
		return nil
	}
	current, err := readAssistantScope(ctx, tx, scope.WorkID)
	if err != nil || current.body != scope || current.stopEpoch != stopEpoch {
		return errors.Join(err, ErrAssistantScope)
	}
	return nil
}

func fenceAddress(fence workconvv1.PublicationFenceV1) (executionID string, epoch int64) {
	if fence.ParentExecutionRequestID != "" {
		return fence.ParentExecutionRequestID, fence.CancelEpoch
	}
	return "", fence.StopEpoch
}

func saveFenceBody(ctx context.Context, tx *sql.Tx, workID, executionID string, epoch int64, operationID string, raw []byte, host bool) error {
	query := `UPDATE assistant_fences SET publication_fence = ?
		WHERE work_id = ? AND execution_id = ? AND epoch = ? AND operation_id = ?
		AND (publication_fence IS NULL OR publication_fence = ?)`
	if host {
		query = `UPDATE assistant_fences SET host_fence = ?
			WHERE work_id = ? AND execution_id = ? AND epoch = ? AND operation_id = ?
			AND (host_fence IS NULL OR host_fence = ?)`
	}
	result, err := tx.ExecContext(ctx, query, raw, workID, executionID, epoch, operationID, raw)
	return requireExactFenceWrite(result, err)
}

func requireExactFenceWrite(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrAssistantConflict
	}
	return err
}

// ConfirmAssistantBrokerStop records the exact process-close proof from the broker.
func (s *Store) ConfirmAssistantBrokerStop(ctx context.Context, request workleasev1.StopFence, ack workleasev1.ClosedAck) error {
	if request.Validate() != nil || !ack.Matches(request.Close) {
		return workleasev1.ErrInvalid
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		return recordFenceAck(ctx, tx, request.Scope.WorkID, "", request.NewGeneration, request.OperationID, request, ack, true)
	})
}

// ConfirmAssistantBrokerCancel records a known terminal dispatch outcome for the exact cancel.
func (s *Store) ConfirmAssistantBrokerCancel(ctx context.Context, request workleasev1.CancelRequest, ack workleasev1.CancelResponse) error {
	if wire.CheckVersion(request.V) != nil || request.Validate() != nil || !ack.Matches(request) ||
		ack.Terminal == nil || ack.Terminal.EndState == workleasev1.OutcomeUnknown {
		return workleasev1.ErrInvalid
	}
	body, err := json.Marshal(ack.LocalState)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := recordFenceAck(ctx, tx, request.Scope.WorkID, request.ExecutionRequestID, request.CancelEpoch,
		request.OperationID, request, ack, true); err != nil {
		return err
	}
	change, err := s.recordAssistantObservation(ctx, tx, request.Attempt, ack.LocalState, "", body)
	if err != nil {
		return err
	}
	return s.commitWork(tx, change)
}

// ConfirmAssistantPublicationFence records the visibility-side ACK. The receipt is kept for helper settlement.
func (s *Store) ConfirmAssistantPublicationFence(ctx context.Context, request workconvv1.PublicationFenceV1, ack workconvv1.PublicationFenceAck) error {
	if !ack.Matches(request) {
		return workleasev1.ErrInvalid
	}
	executionID, epoch := fenceAddress(request)
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		if err := recordFenceAck(ctx, tx, request.Scope.WorkID, executionID, epoch, request.OperationID, request, ack, false); err != nil {
			return err
		}
		for _, outcome := range ack.Outcomes {
			if err := applyAssistantFenceOutcome(ctx, tx, executionID, outcome); err != nil {
				return err
			}
		}
		return nil
	})
}

func applyAssistantFenceOutcome(ctx context.Context, tx *sql.Tx, executionID string, outcome workconvv1.FenceOutcome) error {
	if outcome.Visible != nil {
		return applyAssistantVisible(ctx, tx, *outcome.Visible, executionID)
	}
	if outcome.Rejected == nil || executionID != "" && executionID != outcome.Rejected.ExecutionRequestID {
		return ErrAssistantConflict
	}
	raw, err := json.Marshal(outcome.Rejected)
	if err != nil {
		return err
	}
	return applyAssistantRejection(ctx, tx, *outcome.Rejected, "delivery_suppressed", raw)
}

func recordFenceAck(ctx context.Context, tx *sql.Tx, workID, executionID string, epoch int64, op string, req, ack any, host bool) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(ack)
	if err != nil {
		return err
	}
	read := `SELECT publication_fence, publication_ack FROM assistant_fences
		WHERE work_id = ? AND execution_id = ? AND epoch = ? AND operation_id = ?`
	write := `UPDATE assistant_fences SET publication_ack = ? WHERE work_id = ? AND execution_id = ? AND epoch = ?`
	if host {
		read = `SELECT host_fence, host_ack FROM assistant_fences
			WHERE work_id = ? AND execution_id = ? AND epoch = ? AND operation_id = ?`
		write = `UPDATE assistant_fences SET host_ack = ? WHERE work_id = ? AND execution_id = ? AND epoch = ?`
	}
	var stored, previous []byte
	err = tx.QueryRowContext(ctx, read, workID, executionID, epoch, op).Scan(&stored, &previous)
	if err != nil {
		return err
	}
	if !bytes.Equal(stored, body) || len(previous) > 0 && !bytes.Equal(previous, raw) {
		return ErrAssistantConflict
	}
	_, err = tx.ExecContext(ctx, write, raw, workID, executionID, epoch)
	return err
}
