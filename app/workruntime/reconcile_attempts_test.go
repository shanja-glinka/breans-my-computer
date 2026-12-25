package workruntime

import (
	"context"
	"testing"
)

// TestExecuteAttemptsAsksOnlyTheNamedAttempt checks design D7: a reconciliation of named attempts asks the executor about those
// attempts only; a request that is not open is not asked.
func TestExecuteAttemptsAsksOnlyTheNamedAttempt(t *testing.T) {
	r := newRig()
	execID := startRunning(t, r)
	ctx := context.Background()
	res, err := NewReconcile(r.st, r.box, r.exec, r.results).ExecuteAttempts(ctx, []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: "not-open"}})
	if err != nil {
		t.Fatalf("reconcile of an unknown attempt: %v", err)
	}
	if res.Checked != 0 {
		t.Fatalf("checked %d attempts for an unknown request, want none", res.Checked)
	}
	res, err = NewReconcile(r.st, r.box, r.exec, r.results).ExecuteAttempts(ctx, []AttemptRef{{WorkID: testWorkID, ExecutionRequestID: execID}})
	if err != nil {
		t.Fatalf("reconcile of the named attempt: %v", err)
	}
	if res.Checked != 1 {
		t.Fatalf("checked %d attempts, want the named one", res.Checked)
	}
}
