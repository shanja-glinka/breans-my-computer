package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// provenanceJournal answers the provenance of the positions of one push and nothing else of the journal.
type provenanceJournal struct {
	workstate.Journal
	stored []workstate.Provenance
	floor  int64
}

// EventProvenance returns the stored records of the test.
func (j provenanceJournal) EventProvenance(_ context.Context, _ string, _, _ int64) ([]workstate.Provenance, error) {
	return j.stored, nil
}

// ProvenanceFloor returns the floor of the test.
func (j provenanceJournal) ProvenanceFloor(context.Context, string) (int64, error) {
	return j.floor, nil
}

func TestPushChecksStoredProvenanceBeforeSending(t *testing.T) {
	event := workstate.JournalEvent{Seq: 7, Kind: "item_accepted", CommandRef: "cmd-7", Origin: "agent", Payload: []byte(`{}`)}
	cases := []struct {
		name    string
		stored  []workstate.Provenance
		floor   int64
		wantErr bool
	}{
		{name: "no record at the floor is a position written before the records", stored: nil, floor: 7},
		{name: "no record above the floor is refused (S01)", stored: nil, floor: 6, wantErr: true},
		{name: "the same record", stored: []workstate.Provenance{{Seq: 7, SourceKind: "agent", SourceID: "cmd-7"}}},
		{
			name: "another execution request", wantErr: true,
			stored: []workstate.Provenance{{Seq: 7, ExecutionRequestID: "req-1", SourceKind: "agent", SourceID: "cmd-7"}},
		},
		{
			name: "another source", wantErr: true,
			stored: []workstate.Provenance{{Seq: 7, SourceKind: "human", SourceID: "cmd-7"}},
		},
		{
			name: "another command", wantErr: true,
			stored: []workstate.Provenance{{Seq: 7, SourceKind: "agent", SourceID: "cmd-other"}},
		},
	}
	for _, tc := range cases {
		uc := &PushEvents{journal: provenanceJournal{stored: tc.stored, floor: tc.floor}}
		err := uc.checkProvenance(t.Context(), "w1", []workstate.JournalEvent{event})
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err = %v, want an error: %v", tc.name, err, tc.wantErr)
		}
	}
}
