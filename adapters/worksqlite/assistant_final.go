package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// CommitAssistantFinal accepts one semantic transition and freezes its private candidate, if any.
// The authenticated action adapter supplies a validated domain transition and Core assigns CandidateSeq later.
func (s *Store) CommitAssistantFinal(ctx context.Context, req workconvv1.ActRequest, candidate *workconvv1.Candidate, transition workstate.Transition) (workconvv1.ActReceipt, error) {
	if wire.CheckVersion(req.V) != nil || req.Validate() != nil || !req.ReactionToolAllowed() || transition == nil {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	receipt := workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: req.InputSet.ActionKey, InputSetRevision: req.InputSet.InputSetRevision,
		InputSetDigest: req.InputSet.Digest, RequestDigest: digest, Outcome: "applied",
	}
	if err := checkAssistantCandidate(req, candidate); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	change, receipt, err := s.commitAssistantFinal(ctx, tx, req, candidate, transition, receipt)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	if err := s.commitWork(tx, change); err != nil {
		return workconvv1.ActReceipt{}, err
	}
	return receipt, nil
}

func checkAssistantCandidate(req workconvv1.ActRequest, candidate *workconvv1.Candidate) error {
	switch req.Tool {
	case "say", "ask", "assignment_notice":
		if candidate == nil || req.Preview == nil {
			return workleasev1.ErrInvalid
		}
	case "silent", "delegate", "react", "cycle_seal":
		if candidate != nil || req.Preview != nil {
			return workleasev1.ErrInvalid
		}
		return nil
	default:
		return workleasev1.ErrInvalid
	}
	shape := *candidate
	shape.CandidateSeq = 1 // Only Core can assign the durable candidate sequence.
	if candidate.CandidateSeq != 0 || !shape.Valid() || candidate.CancelEpoch != 0 ||
		candidate.WorkID != req.Scope.WorkID || candidate.ContainerID != req.Scope.ContainerID ||
		candidate.ConversationID != req.Scope.ConversationID || candidate.Payload.ItemID != req.ItemID ||
		!sameAssistantSet(candidate.Payload.InputSet, req.InputSet) || candidate.Preview != *req.Preview {
		return workleasev1.ErrInvalid
	}
	// The journal event that carries the candidate must fit one event that Core accepts (IMPL-083 phase 4 P1).
	raw, err := workconvv1.EncodeJournalCandidate(*candidate)
	if err != nil || len(raw) > workbridgev1.MaxEventPayloadBytes {
		return workleasev1.ErrInvalid
	}
	switch req.Tool {
	case "say":
		if candidate.Payload.Kind != workconvv1.WorkFinal {
			return workleasev1.ErrInvalid
		}
	case "ask":
		if candidate.Payload.Kind != workconvv1.WorkQuestion && candidate.Payload.Kind != workconvv1.WorkForm {
			return workleasev1.ErrInvalid
		}
	case "assignment_notice":
		if candidate.Payload.Kind != workconvv1.WorkNotice || req.ContextClass != workleasev1.ScheduledAssignment {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

// sameAssistantSet reports whether a visible message names the input set of its action. The identity is the work, the execution, the
// native turn, the revision and the set digest, which does not depend on the call that carried the set: the message of a say carries
// the input set of the call that previewed it (IMPL-083 phase 4 §5.3), so the call ids of the two may differ.
func sameAssistantSet(a, b workleasev1.InputSetReceipt) bool {
	return a.Valid() && b.Valid() && a.ActionKey.WorkID == b.ActionKey.WorkID &&
		a.ActionKey.ExecutionRequestID == b.ActionKey.ExecutionRequestID && a.ActionKey.NativeTurnID == b.ActionKey.NativeTurnID &&
		a.InputSetRevision == b.InputSetRevision && a.Digest == b.Digest
}

func (s *Store) commitAssistantFinal(ctx context.Context, tx *sql.Tx, req workconvv1.ActRequest, candidate *workconvv1.Candidate, transition workstate.Transition, receipt workconvv1.ActReceipt) (workChange, workconvv1.ActReceipt, error) {
	id := receipt.ActionKey.ExecutionRequestID
	a, err := readAssistantAttempt(ctx, tx, id)
	if err != nil {
		return noWorkChange, receipt, err
	}
	if a.finalKey != nil {
		if *a.finalKey != receipt.ActionKey {
			// The semantic step of the attempt closed with another action, such as a call the model repeated under a new call id
			// after its answer was lost: the representative gets a refusal it can read, and nothing is written (IMPL-083 phase 4).
			receipt.Outcome, receipt.Reason = "stale", "final_already_applied"
			return noWorkChange, receipt, nil
		}
		return noWorkChange, receipt, replayAssistantFinal(ctx, tx, receipt, a, candidate)
	}
	outcome, err := assistantFinalAllowed(ctx, tx, req, a)
	if err != nil {
		return noWorkChange, receipt, err
	}
	if outcome != "" {
		receipt.Outcome, receipt.Reason = outcome, outcome
		return noWorkChange, receipt, nil
	}
	if candidate != nil && candidate.StopEpoch != a.start.StopEpoch {
		return noWorkChange, receipt, ErrAssistantScope
	}
	ref := "assistant-final:" + receipt.RequestDigest
	step, err := s.applyInTx(ctx, tx, req.Scope.WorkID, ref, receipt.RequestDigest, transition, nil, nil)
	if err != nil || step.refusal != nil {
		return noWorkChange, receipt, errors.Join(err, step.refusal)
	}
	if !step.write || !step.receipt.Applied {
		return noWorkChange, receipt, ErrAssistantConflict
	}
	digest := receipt.RequestDigest
	if candidate != nil {
		digest = candidate.RenderDigest
		if err := insertAssistantPublication(ctx, tx, *candidate); err != nil {
			return noWorkChange, receipt, err
		}
		// The event carrying the candidate takes the next seq of the work, in this transaction, and Core stages it from the push (IMPL-083 phase 4 P1).
		if err := appendCandidateEvent(ctx, tx, *candidate, step.state.NextSeq, s.clock.Now()); err != nil {
			return noWorkChange, receipt, err
		}
	}
	key, err := json.Marshal(receipt.ActionKey)
	if err != nil {
		return noWorkChange, receipt, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE assistant_attempts SET final_key = ?, final_digest = ?, final_request_digest = ? WHERE execution_id = ?`,
		key, digest, receipt.RequestDigest, id)
	return step.change, receipt, err
}

func replayAssistantFinal(ctx context.Context, tx *sql.Tx, receipt workconvv1.ActReceipt, a assistantAttempt, candidate *workconvv1.Candidate) error {
	var reservedDigest string
	err := tx.QueryRowContext(ctx, `SELECT final_request_digest FROM assistant_attempts WHERE execution_id = ?`,
		receipt.ActionKey.ExecutionRequestID).Scan(&reservedDigest)
	if err != nil {
		return err
	}
	if *a.finalKey != receipt.ActionKey || reservedDigest != receipt.RequestDigest {
		return ErrAssistantConflict
	}
	if candidate == nil {
		return nil
	}
	var body []byte
	err = tx.QueryRowContext(ctx, `SELECT candidate FROM assistant_publications WHERE work_id = ? AND text_id = ?`,
		candidate.WorkID, candidate.Payload.TextID).Scan(&body)
	if err != nil {
		return err
	}
	var saved workconvv1.Candidate
	if json.Unmarshal(body, &saved) != nil || !sameAssistantJSON(saved, candidate) {
		return ErrAssistantConflict
	}
	return nil
}

func assistantFinalAllowed(ctx context.Context, tx *sql.Tx, req workconvv1.ActRequest, a assistantAttempt) (string, error) {
	scope, err := readAssistantScope(ctx, tx, req.Scope.WorkID)
	if err != nil {
		return "", err
	}
	if scope.body != req.Scope || scope.stopEpoch != a.start.StopEpoch || a.start.Scope != req.Scope ||
		a.start.ItemID != req.ItemID || a.start.RequestDigest != req.StartDigest ||
		a.start.Context.Class != req.ContextClass || a.start.Context.MoodEpoch != req.MoodEpoch ||
		a.start.Participant.AgentID != req.AgentID || a.nativeID != req.InputSet.ActionKey.NativeTurnID ||
		a.host == nil || a.host.Stage != workleasev1.Running || a.terminal != nil {
		return "", ErrAssistantScope
	}
	if err := assistantAttemptUncancelled(ctx, tx, a.start); err != nil {
		return "", err
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_steers WHERE execution_id = ? AND disposition = 'pending')`,
		a.start.ExecutionRequestID).Scan(&pending); err != nil {
		return "", err
	}
	if pending {
		return "input_not_settled", nil
	}
	if a.revision != req.InputSet.InputSetRevision || !slices.Equal(a.inputs, req.InputSet.Inputs) {
		return "input_revision_changed", nil
	}
	return "", nil
}
