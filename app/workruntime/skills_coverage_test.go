package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestNativeCoverageUsesActualAttemptIdentityAndEligibleOutcome(t *testing.T) {
	state := work.State{Work: work.Work{ID: "w", Participants: []work.Participant{{ID: "reader"}}}, Items: []work.Item{{ID: "current-task", AssigneeID: "reader", Generation: 1, State: work.ItemRunning}}, Attempts: []work.Attempt{{ID: "current", ExecutionRequestID: "current-ex", ItemID: "current-task", ParticipantID: "reader", Generation: 1, Outcome: work.OutcomeOpen}}}
	session := workstate.SkillSession{Coverage: []workstate.SkillCoverage{{ExecutionRequestID: "current-ex", ParticipantID: "reader", ItemID: "part", PacketVersion: "v", PageNumber: 1}, {ExecutionRequestID: "current-ex", ParticipantID: "foreign", ItemID: "part", PacketVersion: "v", PageNumber: 99}}}
	for i, outcome := range []work.AttemptOutcome{work.OutcomeSubmitted, work.OutcomeSuspended, work.OutcomeContinued, work.OutcomeFailed, work.OutcomeCancelled, work.OutcomeUnknownEffect, work.OutcomeSuperseded, work.OutcomeOpen} {
		id := string(outcome)
		state.Attempts = append(state.Attempts, work.Attempt{ID: id, ExecutionRequestID: id, ParticipantID: "reader", Outcome: outcome})
		session.PriorCoverage = append(session.PriorCoverage, workstate.SkillCoverage{ExecutionRequestID: id, ParticipantID: "reader", Outcome: id, ItemID: "part", PacketVersion: "v", PageNumber: i + 2})
	}
	// Neither an invented completed record nor metadata contradicting a failed real attempt establishes coverage.
	session.PriorCoverage = append(session.PriorCoverage, workstate.SkillCoverage{ExecutionRequestID: "invented", ParticipantID: "reader", Outcome: string(work.OutcomeSubmitted), ItemID: "part", PacketVersion: "v", PageNumber: 40}, workstate.SkillCoverage{ExecutionRequestID: string(work.OutcomeFailed), ParticipantID: "reader", Outcome: string(work.OutcomeSubmitted), ItemID: "part", PacketVersion: "v", PageNumber: 41})
	got := skillAcceptanceCoverage(session, state, "reader", "current-ex")
	if len(got.Current) != 1 || len(got.Prior) != 3 {
		t.Fatalf("unverified coverage admitted: %+v", got)
	}
	state.Attempts[0].Outcome = work.OutcomeCancelled
	got = skillAcceptanceCoverage(session, state, "reader", "current-ex")
	if len(got.Current) != 0 || len(got.Prior) != 0 {
		t.Fatalf("cancelled current attempt received coverage: %+v", got)
	}
}
