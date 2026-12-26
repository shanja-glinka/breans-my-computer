package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestANativeCompletionKeepsTheFactsOfItsRun (IMPL-072 A1, A2; live check of 17 November, defect 1): on the computer a participant with the Work
// skill ends its turn by a native completion, and the report of Core for it carries how the turn began and the size of its context. The attempt keeps
// them whether the participant prepared its action or not, through the store and the recorder the computer runs, not only for a plain result.
func TestANativeCompletionKeepsTheFactsOfItsRun(t *testing.T) {
	for name, prepare := range map[string]bool{"prepared action": true, "no prepared action": false} {
		t.Run(name, func(t *testing.T) {
			r := newNativeRig(t, (*worksqlite.Store).SetTaskSession)
			if a := r.load(t).Attempts[0]; a.Snapshot.SessionKey == "" {
				t.Fatalf("the turn runs without a session of its task: %+v", a.Snapshot)
			}
			if prepare {
				if got := r.prepare(t, "delegate-1", workbridgev1.Action{
					Action: workbridgev1.ActionDelegate, Parts: []workbridgev1.DelegatedPart{{AssigneeID: "bob", Goal: "delegated primary task"}},
					Understanding: &workbridgev1.ActionUnderstanding{Summary: "I will pass this task to the team.", DoneWhen: []string{"The requested work is complete."}},
				}); got.Status != "pending" {
					t.Fatalf("prepare %+v", got)
				}
			}
			rep := workstate.ExecutionReport{
				ExecutionRequestID: r.binding.Ref.ExecutionRequestID, Status: workstate.ExecutionSucceeded, Result: "native summary",
				Continuation: work.ContinuationResumed, ContextTokens: 132117, OutputTokens: 1212,
			}
			got, err := workruntime.NewRecordResult(r.store).WithClock(testClock()).Execute(context.Background(), workruntime.ResultRequest{WorkID: workID, Report: rep})
			if err != nil || !got.Recorded {
				t.Fatalf("report: %+v %v", got, err)
			}
			a := r.load(t).Attempts[0]
			if a.Continuation != work.ContinuationResumed || a.ContextTokens != 132117 || a.OutputTokens != 1212 {
				t.Fatalf("the attempt lost the facts of its run: continuation %q, context %d, output %d", a.Continuation, a.ContextTokens, a.OutputTokens)
			}
			if a.Outcome == "" {
				t.Fatalf("the completion was not recorded with them: %+v", a)
			}
		})
	}
}
