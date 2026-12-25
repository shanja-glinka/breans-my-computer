package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ReserveAssistantRoots commits the split and both exact binding offers in one Work transaction.
func (s *Store) ReserveAssistantRoots(ctx context.Context, scope workleasev1.WorkScope, sourceItemID string, expectedRevision int64, offers [2]workconvv1.BindAssignment) error {
	if !scope.Valid() || !workleasev1.ValidIDs(sourceItemID) || expectedRevision < 1 {
		return workleasev1.ErrInvalid
	}
	var roots [2]work.AssistantRoot
	for i, offer := range offers {
		if wire.CheckVersion(offer.V) != nil || offer.Validate() != nil ||
			offer.Intent.OwnerID != scope.OwnerID || offer.Intent.WorkID != scope.WorkID ||
			offer.Intent.SourceInputID != offers[0].Intent.SourceInputID || offer.Intent.Ordinal != i+1 {
			return workleasev1.ErrInvalid
		}
		roots[i] = work.AssistantRoot{ItemID: offer.ItemID, Goal: offer.Understanding}
	}
	digest, err := workleasev1.DigestOf(struct {
		Scope            workleasev1.WorkScope
		ExpectedRevision int64
		Offers           [2]workconvv1.BindAssignment
	}{scope, expectedRevision, offers})
	if err != nil {
		return err
	}
	ref := "assistant-split:" + sourceItemID
	source := offers[0].Intent.SourceInputID
	_, _, err = s.applyWithHook(ctx, scope.WorkID, ref, digest, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.SplitAssistantRoot(work.AssistantRootSplit{
			CommandRef: ref, SourceItemID: sourceItemID, ExpectedRevision: expectedRevision, Roots: roots,
		})
	}, nil, func(ctx context.Context, tx *sql.Tx, _ step) error {
		if err := checkAssistantSplitSource(ctx, tx, scope, sourceItemID, source); err != nil {
			return err
		}
		for _, offer := range offers {
			if err := saveAssistantAssignment(ctx, tx, offer); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

func checkAssistantSplitSource(ctx context.Context, tx *sql.Tx, scope workleasev1.WorkScope, itemID, inputID string) error {
	active, err := readAssistantScope(ctx, tx, scope.WorkID)
	if err != nil {
		return err
	}
	if active.body != scope || active.stopEpoch != 0 {
		return ErrAssistantScope
	}
	var source []byte
	err = tx.QueryRowContext(ctx, `SELECT i.body FROM assistant_inputs i JOIN receipts r ON r.work_id = i.work_id
		AND r.command_id = 'site:' || i.command_id WHERE i.work_id = ? AND i.input_id = ? AND r.applied = 1`,
		scope.WorkID, inputID).Scan(&source)
	if err != nil {
		return err
	}
	var input workbridgev1.WorkInput
	if json.Unmarshal(source, &input) != nil || input.Validate() != nil || input.Scope != scope ||
		input.Origin.SourceKind != workleasev1.OwnerMessage || input.Origin.OriginalAuthor != scope.OwnerID || input.ItemID != itemID {
		return ErrAssistantScope
	}
	return nil
}

func saveAssistantAssignment(ctx context.Context, tx *sql.Tx, offer workconvv1.BindAssignment) error {
	body, err := json.Marshal(offer)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO assistant_assignments(work_id, source_input_id, ordinal, item_id, offer)
		VALUES (?, ?, ?, ?, ?)`, offer.Intent.WorkID, offer.Intent.SourceInputID, offer.Intent.Ordinal, offer.ItemID, body)
	return err
}

// PendingAssistantAssignments reads bound-root offers that still need a terminal answer.
func (s *Store) PendingAssistantAssignments(ctx context.Context, limit int) ([]workconvv1.BindAssignment, error) {
	if limit < 1 || limit > workleasev1.MaxBatch {
		return nil, workleasev1.ErrInvalid
	}
	return queryAll(ctx, s.db, `SELECT a.offer FROM assistant_assignments a JOIN assistant_work w USING (work_id)
		JOIN items i ON i.work_id = a.work_id AND i.id = a.item_id WHERE w.stop_epoch = 0 AND
		i.state = 'waiting' AND i.wait_reason = 'binding_pending' AND (a.ack IS NULL OR a.ack_outcome = 'binding_pending')
		ORDER BY a.work_id, a.source_input_id, a.ordinal LIMIT ?`, scanAssistantAssignment, limit)
}

func scanAssistantAssignment(row *sql.Rows) (workconvv1.BindAssignment, error) {
	var offer workconvv1.BindAssignment
	var body []byte
	if err := row.Scan(&body); err != nil {
		return offer, err
	}
	if json.Unmarshal(body, &offer) != nil || wire.CheckVersion(offer.V) != nil || offer.Validate() != nil {
		return offer, ErrAssistantConflict
	}
	return offer, nil
}

// ConfirmAssistantAssignment applies a matching authoritative binding revision.
func (s *Store) ConfirmAssistantAssignment(ctx context.Context, offer workconvv1.BindAssignment, ack workconvv1.BindAck) error {
	if !ack.Matches(offer) {
		return workleasev1.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	replay, err := validateAssistantAssignment(ctx, tx, offer, ack)
	if err != nil || replay {
		return err
	}
	change, err := s.recordAssistantAssignment(ctx, tx, offer, ack)
	if err != nil {
		return err
	}
	return s.commitWork(tx, change)
}

func validateAssistantAssignment(ctx context.Context, tx *sql.Tx, offer workconvv1.BindAssignment, ack workconvv1.BindAck) (bool, error) {
	var stored, previous []byte
	err := tx.QueryRowContext(ctx, `SELECT offer, ack FROM assistant_assignments WHERE work_id = ? AND item_id = ?`,
		offer.Intent.WorkID, offer.ItemID).Scan(&stored, &previous)
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(offer)
	if err != nil || !bytes.Equal(body, stored) {
		return false, errors.Join(err, ErrAssistantConflict)
	}
	if len(previous) == 0 {
		return false, nil
	}
	var old workconvv1.BindAck
	if json.Unmarshal(previous, &old) != nil || !old.Matches(offer) {
		return false, ErrAssistantConflict
	}
	if old == ack {
		return true, nil
	}
	if old.Outcome != "binding_pending" || ack.BindingRevision <= old.BindingRevision ||
		ack.AssignmentID != "" && ack.AssignmentID != old.AssignmentID {
		return false, ErrAssistantConflict
	}
	return false, nil
}

func (s *Store) recordAssistantAssignment(ctx context.Context, tx *sql.Tx, offer workconvv1.BindAssignment, ack workconvv1.BindAck) (workChange, error) {
	raw, err := json.Marshal(ack)
	if err != nil {
		return noWorkChange, err
	}
	var result step
	if ack.Outcome != "binding_pending" {
		digest := workleasev1.Digest(raw)
		ref := "assistant-bind:" + digest
		result, err = s.applyInTx(ctx, tx, offer.Intent.WorkID, ref, digest, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.ResolveAssistantRoot(ref, offer.ItemID, ack.Outcome)
		}, nil, nil)
		if err != nil || result.refusal != nil {
			return noWorkChange, errors.Join(err, result.refusal)
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE assistant_assignments SET ack = ?, ack_outcome = ?,
		assignment_id = COALESCE(NULLIF(?, ''), assignment_id) WHERE work_id = ? AND item_id = ?`,
		raw, ack.Outcome, ack.AssignmentID, offer.Intent.WorkID, offer.ItemID)
	return result.change, err
}
