package worksqlite_test

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestPublicationProvenanceCoversEveryJournalPosition stages a final on the real assistant path and checks that every stored
// position of the work has one record: the source of its event, and for the candidate its execution request.
func TestPublicationProvenanceCoversEveryJournalPosition(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	f.observeRunning(t, req)
	action := assistantAction(t, req, "final", "say", input.Origin)
	c := assistantCandidate(t, action)
	action.Preview = &c.Preview
	if ack, err := f.store.CommitAssistantFinal(t.Context(), action, &c, noChange); err != nil || !ack.Matches(action) || ack.Outcome != "applied" {
		t.Fatalf("stage final: %+v %v", ack, err)
	}
	if n := len(candidateEvents(t, f)); n != 1 {
		t.Fatalf("%d candidate events, want 1", n)
	}
	tail, err := f.store.Tail(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.store.JournalEvents(t.Context(), workID, 1, int(tail))
	if err != nil {
		t.Fatal(err)
	}
	records, err := f.store.EventProvenance(t.Context(), workID, 1, tail)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != len(events) || len(events) == 0 {
		t.Fatalf("%d records for %d events", len(records), len(events))
	}
	for i, e := range events {
		want := workstate.Provenance{Seq: e.Seq, SourceKind: e.Origin, SourceID: e.CommandRef, CreatedAt: e.At}
		if e.Kind == workconvv1.JournalCandidateKind {
			want.ExecutionRequestID = c.ExecutionRequestID
		}
		if records[i] != want {
			t.Fatalf("position %d: record %+v, want %+v", e.Seq, records[i], want)
		}
	}
}
