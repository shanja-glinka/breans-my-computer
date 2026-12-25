package workbridge

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// stagedRecorder is the state store's record of a candidate Core staged: the exact receipt moves the candidate from delivery_pending to its
// staged sequence, and a repeat of the same receipt changes nothing (worksqlite.Store.ConfirmAssistantCandidate).
type stagedRecorder interface {
	ConfirmAssistantCandidate(context.Context, workconvv1.Candidate) error
}

// confirmStaged applies the receipts Core answered to one push (IMPL-083 phase 4 P1). Every candidate event with a seq up to the position Core
// confirmed must have exactly one receipt that names its scope, its source seq, its text and its digest. A receipt that is missing, repeated, names
// no candidate of the push, or does not match its candidate refuses the push: the position does not advance, and the event is sent again. The
// receipts are recorded before the push returns its position, so the position never runs ahead of the candidates Workcore holds.
func confirmStaged(ctx context.Context, states StateLoader, events []workstate.JournalEvent, resp workbridgev1.EventsResponse) error {
	pending := make(map[int64]workstate.JournalEvent)
	for _, e := range events {
		if e.Kind == workconvv1.JournalCandidateKind && e.Seq <= resp.ConfirmedSeq {
			pending[e.Seq] = e
		}
	}
	if len(pending) == 0 && len(resp.Staged) == 0 {
		return nil
	}
	recorder, ok := states.(stagedRecorder)
	if !ok {
		return errors.New("the state store cannot record a staged candidate")
	}
	if len(resp.Staged) != len(pending) {
		return fmt.Errorf("core answered %d receipts for %d candidates", len(resp.Staged), len(pending))
	}
	for _, r := range resp.Staged {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("receipt of seq %d: %w", r.SourceSeq, err)
		}
		e, ok := pending[r.SourceSeq]
		if !ok {
			return fmt.Errorf("core answered a receipt for seq %d, which this push did not carry as a candidate", r.SourceSeq)
		}
		delete(pending, r.SourceSeq)
		c, err := workconvv1.DecodeJournalCandidate(e.Payload)
		if err != nil {
			return fmt.Errorf("candidate of seq %d: %w", e.Seq, err)
		}
		digest, err := workconvv1.CandidateDigest(c)
		if err != nil {
			return fmt.Errorf("candidate of seq %d: %w", e.Seq, err)
		}
		if !r.Matches(c.PublicationScope, e.Seq, c.Payload.TextID, digest) {
			return fmt.Errorf("receipt of seq %d does not name its candidate", e.Seq)
		}
		c.CandidateSeq = r.CandidateSeq
		if err := recorder.ConfirmAssistantCandidate(ctx, c); err != nil {
			return fmt.Errorf("record staged candidate of seq %d: %w", e.Seq, err)
		}
	}
	return nil
}
