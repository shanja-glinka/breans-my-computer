package workbridge

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// stagedFixture returns the first candidate of the staged fixture of the wire contract, unassigned.
func stagedFixture(t *testing.T) workconvv1.Candidate {
	t.Helper()
	raw, err := os.ReadFile("../../shared/internal/wire/workleasev1/testdata/staged_work_pull_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name string
		Body json.RawMessage
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, f := range cases {
		if f.Name != "private final progress question form notice" {
			continue
		}
		var page workconvv1.CandidateResponse
		if err := json.Unmarshal(f.Body, &page); err != nil || len(page.Candidates) == 0 {
			t.Fatalf("candidate fixture: %v", err)
		}
		c := page.Candidates[0]
		c.CandidateSeq = 0
		return c
	}
	t.Fatal("candidate fixture missing")
	return workconvv1.Candidate{}
}

// stagedStates records the candidates Workcore confirmed. It loads no state: confirmStaged does not ask it for any.
type stagedStates struct {
	StateLoader
	confirmed []workconvv1.Candidate
}

func (s *stagedStates) ConfirmAssistantCandidate(_ context.Context, c workconvv1.Candidate) error {
	s.confirmed = append(s.confirmed, c)
	return nil
}

// plainStates is a state store that cannot record a staged candidate.
type plainStates struct{ StateLoader }

func stagedEvent(t *testing.T, seq int64, c workconvv1.Candidate) workstate.JournalEvent {
	t.Helper()
	payload, err := workconvv1.EncodeJournalCandidate(c)
	if err != nil {
		t.Fatal(err)
	}
	return workstate.JournalEvent{Seq: seq, Kind: workconvv1.JournalCandidateKind, Payload: payload}
}

func stagedReceipt(t *testing.T, c workconvv1.Candidate, seq, candidateSeq int64) workbridgev1.StagedCandidate {
	t.Helper()
	digest, err := workconvv1.CandidateDigest(c)
	if err != nil {
		t.Fatal(err)
	}
	return workbridgev1.StagedCandidate{
		PublicationScope: c.PublicationScope, SourceSeq: seq, TextID: c.Payload.TextID, Digest: digest, CandidateSeq: candidateSeq,
	}
}

func TestConfirmStagedRecordsTheExactReceipt(t *testing.T) {
	c := stagedFixture(t)
	states := &stagedStates{}
	resp := workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{stagedReceipt(t, c, 2, 7)}}
	if err := confirmStaged(context.Background(), states, []workstate.JournalEvent{stagedEvent(t, 2, c)}, resp); err != nil {
		t.Fatal(err)
	}
	if len(states.confirmed) != 1 || states.confirmed[0].CandidateSeq != 7 {
		t.Fatalf("recorded %+v, want one candidate at sequence 7", states.confirmed)
	}
}

func TestConfirmStagedRefusesAnyReceiptThatIsNotExact(t *testing.T) {
	c := stagedFixture(t)
	event := []workstate.JournalEvent{stagedEvent(t, 2, c)}
	good := stagedReceipt(t, c, 2, 7)

	wrongDigest := good
	wrongDigest.Digest = "sha256:" + strings.Repeat("a", 64)
	wrongText := good
	wrongText.TextID = "text-elsewhere"
	wrongScope := good
	wrongScope.BindingSnapshotID = "binding-elsewhere"
	unassigned := good
	unassigned.CandidateSeq = 0
	elsewhere := stagedReceipt(t, c, 9, 7)

	cases := map[string]struct {
		events []workstate.JournalEvent
		resp   workbridgev1.EventsResponse
	}{
		"missing receipt":         {event, workbridgev1.EventsResponse{ConfirmedSeq: 2}},
		"repeated receipt":        {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{good, good}}},
		"receipt of no candidate": {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{elsewhere}}},
		"other digest":            {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{wrongDigest}}},
		"other text":              {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{wrongText}}},
		"other scope":             {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{wrongScope}}},
		"no candidate sequence":   {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{unassigned}}},
		"receipt beyond the push": {event, workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{good, stagedReceipt(t, c, 3, 8)}}},
	}
	for name, tc := range cases {
		states := &stagedStates{}
		if err := confirmStaged(context.Background(), states, tc.events, tc.resp); err == nil {
			t.Fatalf("%s: the push was accepted", name)
		}
		if len(states.confirmed) != 0 {
			t.Fatalf("%s: a candidate was recorded before the refusal", name)
		}
	}
}

func TestConfirmStagedWaitsForCandidatesBeyondTheConfirmedPosition(t *testing.T) {
	c := stagedFixture(t)
	states := &stagedStates{}
	events := []workstate.JournalEvent{stagedEvent(t, 3, c)}
	if err := confirmStaged(context.Background(), states, events, workbridgev1.EventsResponse{ConfirmedSeq: 2}); err != nil {
		t.Fatalf("a candidate not yet confirmed was refused: %v", err)
	}
	if len(states.confirmed) != 0 {
		t.Fatal("a candidate beyond the confirmed position was recorded")
	}
}

func TestConfirmStagedNeedsNoRecorderWithoutCandidates(t *testing.T) {
	plain := workstate.JournalEvent{Seq: 1, Kind: "item_created", Payload: []byte(`{"items":[]}`)}
	if err := confirmStaged(context.Background(), plainStates{}, []workstate.JournalEvent{plain}, workbridgev1.EventsResponse{ConfirmedSeq: 1}); err != nil {
		t.Fatalf("a push without candidates was refused: %v", err)
	}
}

func TestConfirmStagedRefusesAStoreThatCannotRecord(t *testing.T) {
	c := stagedFixture(t)
	resp := workbridgev1.EventsResponse{ConfirmedSeq: 2, Staged: []workbridgev1.StagedCandidate{stagedReceipt(t, c, 2, 7)}}
	if err := confirmStaged(context.Background(), plainStates{}, []workstate.JournalEvent{stagedEvent(t, 2, c)}, resp); err == nil {
		t.Fatal("a store without a recorder accepted a receipt")
	}
}
