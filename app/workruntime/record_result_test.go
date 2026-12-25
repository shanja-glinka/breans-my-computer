package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRecordResultIsIdempotentPerReport checks that a repeated final report is a receipt replay that runs
// no transition, and that a report that is not final changes nothing.
func TestRecordResultIsIdempotentPerReport(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	execID := r.execID(t)
	report := workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionSucceeded, Result: "summary done", Evidence: []string{"e1"}}
	req := ResultRequest{WorkID: testWorkID, Report: report}

	first, err := r.results.Execute(context.Background(), req)
	if err != nil || !first.Recorded || !first.Receipt.Applied {
		t.Fatalf("the first report: recorded=%v applied=%v err=%v", first.Recorded, first.Receipt.Applied, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item after the result: %s, want submitted", it.State)
	}
	runs := r.st.runs
	second, err := r.results.Execute(context.Background(), req)
	if err != nil {
		t.Fatalf("the repeated report: %v", err)
	}
	if !second.Receipt.Replayed || r.st.runs != runs {
		t.Fatalf("the repeated report published again: replayed=%v runs=%d want %d", second.Receipt.Replayed, r.st.runs, runs)
	}

	applies := r.st.applies
	running, err := r.results.Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: execID, Status: workstate.ExecutionRunning}})
	if err != nil || running.Recorded {
		t.Fatalf("a running report: recorded=%v err=%v, want nothing recorded", running.Recorded, err)
	}
	if r.st.applies != applies {
		t.Fatal("a running report reached the store")
	}
}
