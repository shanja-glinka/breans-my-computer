package workstate

import "context"

// Provenance is the local record of one journal position of a work (IMPL-083 phase 5). It names the execution request of the
// candidate the position carries, the trace parent of its write, and the source the journal names for the position. A
// position written before the records existed has none.
type Provenance struct {
	// Seq is the journal position the record belongs to.
	Seq int64
	// ExecutionRequestID is the execution request of the candidate the position carries, or empty for any other event.
	ExecutionRequestID string
	// TraceParent is the trace parent stored with the write, or empty when no trace carrier reaches the journal.
	TraceParent string
	// SourceKind is the origin of the command that wrote the position: human, agent or system.
	SourceKind string
	// SourceID is the command reference the position was written under, empty for a baseline position.
	SourceID string
	// CreatedAt is the time text of the event the record belongs to.
	CreatedAt string
}

// ProvenanceJournal is the part of a journal of works that keeps the provenance records of its positions (IMPL-083 phase 5). A
// push checks the records of its events through it before it sends them. It is a separate port, so a journal without records
// keeps its interface as it is.
type ProvenanceJournal interface {
	// EventProvenance returns the provenance records of the positions of the work from seq from through seq to, in order. A
	// position written before the records existed has none and is not returned.
	EventProvenance(ctx context.Context, workID string, from, to int64) ([]Provenance, error)
	// ProvenanceFloor returns the last position of the work written before the records existed, or 0 for a work that had
	// none. Every position above it has a record (IMPL-083 phase 5 S01).
	ProvenanceFloor(ctx context.Context, workID string) (int64, error)
}
