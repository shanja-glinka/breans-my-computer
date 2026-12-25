package claudesession

import (
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

func TestWorkObservesRawClaudeResultAheadOfSteeredInput(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	thread := h.srv.find(id)
	type frame struct {
		kind, inputID, turnID string
		ordinal               int64
	}
	frames := make(chan frame, 8)
	thread.mu.Lock()
	thread.proc.observeWorkFrame = func(_ string, kind, _, inputID, turnID string, ordinal int64) {
		frames <- frame{kind: kind, inputID: inputID, turnID: turnID, ordinal: ordinal}
	}
	thread.mu.Unlock()
	f.send(lifecycle("u1", "started"))
	nextEventKind(t, h.srv.Events(), ports.AgentTurnStarted)
	nextEventKind(t, h.srv.Events(), ports.AgentUserMessageCompleted)
	turn, err := h.srv.SteerTurn(t.Context(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "new-fact"})
	if err != nil || turn != "u1" {
		t.Fatalf("steer: %q, %v", turn, err)
	}
	f.send(resultLine("success", false, 1, 0, 0, 1))
	f.send(lifecycle("u2", "started"))
	f.send(assistantText("answer based on new-fact"))

	got := make([]frame, 4)
	for i := range got {
		select {
		case got[i] = <-frames:
		case <-time.After(time.Second):
			t.Fatal("raw frame absent")
		}
	}
	if got[1].kind != "result" || got[2].kind != "command_lifecycle:started" || got[2].inputID != "u2" ||
		got[3].kind != "assistant" || got[3].turnID != "u1" {
		t.Fatalf("raw frame order: %+v", got)
	}
	proof := workleasev1.RawOrder{
		Provider: "claude", SessionID: id, ProcessGeneration: 1, RequestID: "u2", InputID: "u2", NativeTurnID: "u1",
		AcceptedOrdinal: got[2].ordinal, AcceptedFrame: got[2].kind,
		UsedOrdinal: got[3].ordinal, UsedFrame: got[3].kind,
		BoundaryOrdinal: got[1].ordinal, BoundaryFrame: got[1].kind,
	}
	if proof.Outcome() != workleasev1.ContinuedAfterBoundary {
		t.Fatalf("normalized turn ID hid raw terminal: %+v", proof)
	}
}
