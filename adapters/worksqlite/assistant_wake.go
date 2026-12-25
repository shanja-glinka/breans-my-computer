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

// ApplyAssistantWake commits the authenticated machine wake at its accepted WorkSeq without introducing a human message.
func (s *Store) ApplyAssistantWake(ctx context.Context, input workbridgev1.WorkInput, wake workconvv1.WakeAck) (workbridgev1.WorkInputAck, error) {
	if wire.CheckVersion(wake.V) != nil || wake.Validate() != nil ||
		input.Origin.SourceKind != workleasev1.AssignmentWake || input.Scope != wake.Scope ||
		input.ItemID != wake.Wake.ItemID || input.WakeID != wake.Wake.WakeID ||
		input.Origin.InputID != wake.InputID || input.Origin.WorkSeq != wake.WorkSeq {
		return workbridgev1.WorkInputAck{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(wake)
	if err != nil {
		return workbridgev1.WorkInputAck{}, err
	}
	ack, _, err := s.applyAssistantInput(ctx, input, digest, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.AcceptAssistantWake("site:"+input.CommandID, wake.Wake.ItemID)
	}, &wake)
	return ack, err
}

func recordAssistantWake(ctx context.Context, tx *sql.Tx, wake workconvv1.WakeAck) error {
	body, err := json.Marshal(wake)
	if err != nil {
		return err
	}
	var saved []byte
	err = tx.QueryRowContext(ctx, `SELECT accepted FROM assistant_wakes WHERE work_id = ? AND wake_id = ?`,
		wake.Scope.WorkID, wake.Wake.WakeID).Scan(&saved)
	if err == nil {
		if !bytes.Equal(saved, body) {
			return ErrAssistantConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_assignments as a WHERE a.work_id = ?
		AND a.item_id = ? AND a.assignment_id = ? AND a.ack_outcome = 'bound')`,
		wake.Scope.WorkID, wake.Wake.ItemID, wake.Wake.AssignmentID).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return ErrAssistantScope
	}
	var runSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(run_seq), 0) FROM assistant_wakes WHERE assignment_id = ?`,
		wake.Wake.AssignmentID).Scan(&runSeq); err != nil {
		return err
	}
	if wake.Wake.RunSeq <= runSeq {
		return ErrAssistantOrder
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO assistant_wakes(work_id, wake_id, input_id, assignment_id, run_seq, accepted)
		VALUES (?, ?, ?, ?, ?, ?)`, wake.Scope.WorkID, wake.Wake.WakeID, wake.InputID, wake.Wake.AssignmentID, wake.Wake.RunSeq, body)
	return err
}

func checkAssistantStartWake(ctx context.Context, tx *sql.Tx, req workleasev1.StartRequest, input workbridgev1.WorkInput) error {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT accepted FROM assistant_wakes WHERE work_id = ? AND wake_id = ? AND input_id = ?`,
		req.Scope.WorkID, input.WakeID, req.InputID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAssistantScope
	}
	if err != nil {
		return err
	}
	var wake workconvv1.WakeAck
	if json.Unmarshal(raw, &wake) != nil || wake.Validate() != nil || wake.Wake.PauseEpoch != req.PauseEpoch ||
		wake.Wake.ItemID != req.ItemID || wake.Scope != req.Scope || wake.InputID != req.InputID || wake.WorkSeq != req.WorkSeq {
		return ErrAssistantConflict
	}
	return nil
}
