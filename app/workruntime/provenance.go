package workruntime

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// checkProvenance compares the events of one push with the provenance stored for their positions, before the push sends
// them (IMPL-083 phase 5 replay). A position with a stored record must carry the execution request and the source that the event
// carries now; a difference is a local error and nothing is sent. The trace parent is stored but not compared, because the
// push transport carries no trace header. A position with no record at or below the floor of the work was written before the
// records existed and is pushed as before; a position above the floor without a record is a local error, and nothing is sent
// (IMPL-083 phase 5 S01). A journal that keeps no records (a test double) has nothing to compare, so the push is not checked against it.
func (uc *PushEvents) checkProvenance(ctx context.Context, workID string, batch []workstate.JournalEvent) error {
	records, ok := uc.journal.(workstate.ProvenanceJournal)
	if !ok || len(batch) == 0 {
		return nil
	}
	stored, err := records.EventProvenance(ctx, workID, batch[0].Seq, batch[len(batch)-1].Seq)
	if err != nil {
		return fmt.Errorf("read provenance of work %q: %w", workID, err)
	}
	floor, err := records.ProvenanceFloor(ctx, workID)
	if err != nil {
		return fmt.Errorf("read provenance floor of work %q: %w", workID, err)
	}
	bySeq := make(map[int64]workstate.Provenance, len(stored))
	for _, p := range stored {
		bySeq[p.Seq] = p
	}
	for _, e := range batch {
		p, ok := bySeq[e.Seq]
		if !ok && e.Seq <= floor {
			continue
		}
		if !ok {
			return fmt.Errorf("provenance of event %d of work %q is missing above its floor %d; nothing is pushed", e.Seq, workID, floor)
		}
		execID, err := executionRequestOf(e.Kind, e.Payload)
		if err != nil {
			return fmt.Errorf("read provenance of event %d of work %q: %w", e.Seq, workID, err)
		}
		if p.ExecutionRequestID != execID || p.SourceKind != e.Origin || p.SourceID != e.CommandRef {
			return fmt.Errorf("provenance of event %d of work %q differs from the event; nothing is pushed", e.Seq, workID)
		}
	}
	return nil
}

// executionRequestOf returns the execution request that an event of the given kind carries: the candidate of an assistant
// publication event, and empty for every other kind.
func executionRequestOf(kind string, payload []byte) (string, error) {
	if kind != workconvv1.JournalCandidateKind {
		return "", nil
	}
	c, err := workconvv1.DecodeJournalCandidate(payload)
	if err != nil {
		return "", err
	}
	return c.ExecutionRequestID, nil
}
