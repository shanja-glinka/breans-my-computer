package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// appendCandidateEvent writes the journal event that carries a staged candidate at seq, the next seq of its work, and moves the sequence past it.
// It runs in the transaction of the final, so the event, the candidate and the transition are one commit (design §4.6, IMPL-083 phase 4 P1).
func appendCandidateEvent(ctx context.Context, tx *sql.Tx, c workconvv1.Candidate, seq int64, now time.Time) error {
	payload, err := workconvv1.EncodeJournalCandidate(c)
	if err != nil {
		return err
	}
	row := journalRow{
		Seq: seq, Kind: workconvv1.JournalCandidateKind, ItemID: c.Payload.ItemID,
		Origin: string(threadcore.OriginAgent), At: nowText(now), Payload: payload,
	}
	if err := appendJournalRow(ctx, tx, c.WorkID, row); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE works SET next_seq = ? WHERE id = ?`, seq+1, c.WorkID)
	return err
}

func insertAssistantPublication(ctx context.Context, tx *sql.Tx, c workconvv1.Candidate) error {
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO assistant_publications(work_id, text_id, execution_id, candidate)
		VALUES (?, ?, ?, ?)`, c.WorkID, c.Payload.TextID, c.ExecutionRequestID, body)
	return err
}

type assistantPublication struct {
	candidate workconvv1.Candidate
	outcome   string
	receipt   []byte
	seq       sql.NullInt64
}

func readAssistantPublication(ctx context.Context, tx *sql.Tx, workID, textID string) (assistantPublication, error) {
	var p assistantPublication
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT candidate, outcome, receipt, candidate_seq FROM assistant_publications
		WHERE work_id = ? AND text_id = ?`, workID, textID).Scan(&raw, &p.outcome, &p.receipt, &p.seq)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrAssistantScope
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal(raw, &p.candidate) != nil || p.candidate.WorkID != workID || p.candidate.Payload.TextID != textID {
		return p, ErrAssistantConflict
	}
	return p, nil
}

// ApplyWorkPublicationRejection writes the precise terminal delivery outcome and makes repeat acknowledgements deterministic.
func (s *Store) ApplyWorkPublicationRejection(ctx context.Context, receipt workconvv1.RejectedReceipt) (workconvv1.WorkPublicationAck, error) {
	if wire.CheckVersion(receipt.V) != nil || receipt.Validate() != nil {
		return workconvv1.WorkPublicationAck{}, workleasev1.ErrInvalid
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return workconvv1.WorkPublicationAck{}, err
	}
	outcome := "delivery_failed"
	if receipt.Fence != nil {
		outcome = "delivery_suppressed"
	}
	err = s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		return applyAssistantRejection(ctx, tx, receipt, outcome, body)
	})
	if err != nil {
		return workconvv1.WorkPublicationAck{}, err
	}
	key := workconvv1.RejectionAckKey{
		Header: wire.V1(), PublicationScope: receipt.PublicationScope, CandidateSeq: receipt.CandidateSeq,
		TextID: receipt.TextID, ExecutionRequestID: receipt.ExecutionRequestID, OutcomeRevision: receipt.OutcomeRevision,
		Disposition: receipt.Disposition, Digest: workleasev1.Digest(body),
	}
	return workconvv1.WorkPublicationAck{Stage: "work_publication", RejectionAckKey: key}, nil
}

func applyAssistantRejection(ctx context.Context, tx *sql.Tx, receipt workconvv1.RejectedReceipt, outcome string, raw []byte) error {
	p, err := readAssistantPublication(ctx, tx, receipt.WorkID, receipt.TextID)
	if err != nil {
		return err
	}
	c := p.candidate
	if c.ExecutionRequestID != receipt.ExecutionRequestID || c.Payload.InputSet.ActionKey != receipt.FinalActionKey ||
		c.PublicationScope != receipt.PublicationScope || c.RenderDigest != receipt.RenderDigest {
		return ErrAssistantConflict
	}
	return setAssistantPublicationOutcome(ctx, tx, p, receipt.CandidateSeq, outcome, raw)
}

// ConfirmAssistantPublication applies the authoritative historical visible receipt from Core.
func (s *Store) ConfirmAssistantPublication(ctx context.Context, receipt workconvv1.VisibleReceipt) error {
	if wire.CheckVersion(receipt.V) != nil || receipt.Validate() != nil {
		return workleasev1.ErrInvalid
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		return applyAssistantVisible(ctx, tx, receipt, "")
	})
}

func applyAssistantVisible(ctx context.Context, tx *sql.Tx, receipt workconvv1.VisibleReceipt, executionID string) error {
	p, err := readAssistantPublication(ctx, tx, receipt.WorkID, receipt.TextID)
	if err != nil {
		return err
	}
	if p.candidate.PublicationScope != receipt.PublicationScope ||
		p.candidate.RenderDigest != receipt.RenderDigest || p.candidate.Payload.Kind != receipt.Kind ||
		executionID != "" && p.candidate.ExecutionRequestID != executionID {
		return ErrAssistantConflict
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return setAssistantPublicationOutcome(ctx, tx, p, receipt.CandidateSeq, "published", body)
}

func setAssistantPublicationOutcome(ctx context.Context, tx *sql.Tx, p assistantPublication, seq int64, outcome string, raw []byte) error {
	if p.seq.Valid && p.seq.Int64 != seq {
		return ErrAssistantConflict
	}
	if p.outcome != "delivery_pending" {
		if p.outcome != outcome || string(p.receipt) != string(raw) {
			return ErrAssistantConflict
		}
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE assistant_publications SET candidate_seq = ?, outcome = ?, receipt = ?
		WHERE work_id = ? AND text_id = ?`, seq, outcome, raw, p.candidate.WorkID, p.candidate.Payload.TextID)
	return err
}

// PendingAssistantPublications reads the private immutable candidates awaiting Core staging.
func (s *Store) PendingAssistantPublications(ctx context.Context, limit int) ([]workconvv1.Candidate, error) {
	if limit < 1 || limit > workleasev1.MaxBatch {
		return nil, workleasev1.ErrInvalid
	}
	return queryAll(ctx, s.db, `SELECT candidate FROM assistant_publications
		WHERE candidate_seq IS NULL AND outcome = 'delivery_pending' ORDER BY rowid LIMIT ?`, scanAssistantCandidate, limit)
}

func scanAssistantCandidate(row *sql.Rows) (workconvv1.Candidate, error) {
	var candidate workconvv1.Candidate
	var body []byte
	if err := row.Scan(&body); err != nil {
		return candidate, err
	}
	if json.Unmarshal(body, &candidate) != nil || candidate.CandidateSeq != 0 {
		return candidate, ErrAssistantConflict
	}
	shape := candidate
	shape.CandidateSeq = 1
	if !shape.Valid() {
		return candidate, ErrAssistantConflict
	}
	return candidate, nil
}

// ConfirmAssistantCandidate remembers the exact Core staging reply, leaving visibility pending.
func (s *Store) ConfirmAssistantCandidate(ctx context.Context, staged workconvv1.Candidate) error {
	if !staged.Valid() {
		return workleasev1.ErrInvalid
	}
	seq := staged.CandidateSeq
	staged.CandidateSeq = 0
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		current, err := readAssistantPublication(ctx, tx, staged.WorkID, staged.Payload.TextID)
		if err != nil {
			return err
		}
		if !sameAssistantJSON(current.candidate, staged) || current.seq.Valid && current.seq.Int64 != seq {
			return ErrAssistantConflict
		}
		_, err = tx.ExecContext(ctx, `UPDATE assistant_publications SET candidate_seq = ? WHERE work_id = ? AND text_id = ?`,
			seq, staged.WorkID, staged.Payload.TextID)
		return err
	})
}
