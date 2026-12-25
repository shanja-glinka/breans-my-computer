package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestUnsentDeadlineFailureUsesExistingBudgetWhileAttemptedTimeoutKeepsEffectHold(t *testing.T) {
	for _, scenario := range []struct {
		name, reason string
		status       workstate.ExecutionStatus
		state        work.ItemState
		wait         work.WaitReason
		attempts     int
	}{
		{"never reserved", "deadline_expired_unsent", workstate.ExecutionFailed, work.ItemReady, "", 1},
		{"possibly launched timeout", "timeout", workstate.ExecutionUnknownEffect, work.ItemWaiting, work.WaitExecutor, 0},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			r := newRig()
			r.register(t)
			r.accept(t, "accept-1", "msg-1")
			r.schedule(t)
			if _, err := r.deliver.Execute(t.Context()); err != nil {
				t.Fatal(err)
			}
			executionID := r.execID(t)
			req := ResultRequest{WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: executionID, Status: scenario.status, Reason: scenario.reason}}
			result, err := r.results.Execute(t.Context(), req)
			if err != nil || !result.Recorded || !result.Receipt.Applied {
				t.Fatalf("record report: %+v, %v", result, err)
			}
			item := r.item(t, "item-1")
			if item.State != scenario.state || item.WaitReason != scenario.wait || item.Attempts != scenario.attempts || item.FailureReason != scenario.reason {
				t.Fatalf("report lost its no-start/effect distinction: %+v", item)
			}
			replay, err := r.results.Execute(t.Context(), req)
			if err != nil || !replay.Receipt.Replayed {
				t.Fatalf("failure report did not replay: %+v, %v", replay, err)
			}
			if item := r.item(t, "item-1"); item.Attempts != scenario.attempts {
				t.Fatalf("replay consumed another attempt: %+v", item)
			}
		})
	}
}
