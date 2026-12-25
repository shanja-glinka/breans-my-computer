package worksqlite_test

import (
	"encoding/json"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// candidateEvents reads the journal of the work and returns its candidate events in order.
func candidateEvents(t *testing.T, f *assistantFixture) []workstate.JournalEvent {
	t.Helper()
	tail, err := f.store.Tail(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.store.JournalEvents(t.Context(), workID, 1, int(max(tail, 1)))
	if err != nil {
		t.Fatal(err)
	}
	var out []workstate.JournalEvent
	for _, e := range events {
		if e.Kind == workconvv1.JournalCandidateKind {
			out = append(out, e)
		}
	}
	return out
}

func TestAssistantFinalStagesItsCandidateInTheJournal(t *testing.T) {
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
	events := candidateEvents(t, f)
	if len(events) != 1 {
		t.Fatalf("%d candidate events after one final, want 1", len(events))
	}
	e := events[0]
	tail, err := f.store.Tail(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	if e.Seq != tail {
		t.Fatalf("candidate event at seq %d, the journal ends at %d", e.Seq, tail)
	}
	if e.Origin != "agent" || e.ItemID != c.Payload.ItemID {
		t.Fatalf("candidate event origin %q item %q", e.Origin, e.ItemID)
	}
	got, err := workconvv1.DecodeJournalCandidate(e.Payload)
	if err != nil {
		t.Fatalf("the candidate event does not carry its candidate: %v", err)
	}
	want, _ := json.Marshal(c)
	back, _ := json.Marshal(got)
	if string(want) != string(back) {
		t.Fatalf("the candidate event carries another candidate:\n%s\n%s", back, want)
	}

	if ack, err := f.store.CommitAssistantFinal(t.Context(), action, &c, noChange); err != nil || !ack.Matches(action) || ack.Outcome != "applied" {
		t.Fatalf("exact replay of the final: %+v %v", ack, err)
	}
	if n := len(candidateEvents(t, f)); n != 1 {
		t.Fatalf("a replayed final wrote %d candidate events, want 1", n)
	}

	// The model repeats its say under a new call id after the answer was lost: the closed step refuses it and writes nothing.
	again := assistantAction(t, req, "final-again", "say", input.Origin)
	c2 := assistantCandidate(t, again)
	again.Preview = &c2.Preview
	if ack, err := f.store.CommitAssistantFinal(t.Context(), again, &c2, noChange); err != nil || !ack.Matches(again) ||
		ack.Outcome != "stale" || ack.Reason != "final_already_applied" {
		t.Fatalf("a second final of the attempt: %+v %v", ack, err)
	}
	if n := len(candidateEvents(t, f)); n != 1 {
		t.Fatalf("a refused second final wrote %d candidate events, want 1", n)
	}
}
