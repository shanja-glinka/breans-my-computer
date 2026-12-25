package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestOldGenerationReportDoesNotConfirmStop checks §9 "an old generation stays history": the first
// attempt failed, the second runs and is being stopped, and a late success of the first attempt is
// recorded without confirming the stop of the second.
func TestOldGenerationReportDoesNotConfirmStop(t *testing.T) {
	apply := func(next work.State, _ []work.Event, _ []work.Outgoing, err error) work.State {
		t.Helper()
		if err != nil {
			t.Fatalf("transition: %v", err)
		}
		return next
	}
	sys := threadcore.OriginSystem
	var s work.State
	s = apply(s.RegisterWork(work.RegisterWorkInput{CommandRef: "reg", Origin: sys, Work: work.Work{
		ID: "w", OwnerID: "owner", RepresentativeID: "p", ConfigRevision: "r1",
		Participants: []work.Participant{{ID: "p", AgentID: "a"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}}))
	s = apply(s.AcceptMessage(work.AcceptMessageInput{CommandRef: "acc", Origin: threadcore.OriginHuman, ItemID: "i", MessageID: "m", AuthorID: "owner", Text: "do it"}))
	s = apply(s.Schedule(work.ScheduleInput{CommandRef: "s1", Origin: sys, Attempts: []work.AttemptSlot{{AttemptID: "a1", ExecutionRequestID: "r1"}}}))
	s = apply(s.FailAttempt(work.FailAttemptInput{CommandRef: "f1", Origin: sys, ExecutionRequestID: "r1", Outcome: work.OutcomeFailed, Reason: "crashed"}))
	s = apply(s.Schedule(work.ScheduleInput{CommandRef: "s2", Origin: sys, Attempts: []work.AttemptSlot{{AttemptID: "a2", ExecutionRequestID: "r2"}}}))
	s = apply(s.Stop(work.StopInput{CommandRef: "stop", Origin: threadcore.OriginHuman, ItemID: "i", ActorID: "owner"}))

	p, err := prepareReport("result:r1:succeeded", workstate.ExecutionReport{ExecutionRequestID: "r1", Status: workstate.ExecutionSucceeded, Result: "late"})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	next, _, _, err := p.transition(s)
	if err != nil {
		t.Fatalf("late report of the old generation: %v", err)
	}
	if it, _ := next.Item("i"); it.State != work.ItemStopping {
		t.Fatalf("item after the old report: %q, want still stopping", it.State)
	}
}
