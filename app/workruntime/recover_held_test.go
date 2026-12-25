package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestRecoverStopsWhenAPassAcksNothing checks that the drain loop runs passes while they acknowledge something and
// stops on the pass that acknowledges nothing. The stop of work-1 is probed on each pass and its probe stays pending,
// so the probe is the failed request: work-1's execute is never started, and the accepted attempt of work-2 is checked.
func TestRecoverStopsWhenAPassAcksNothing(t *testing.T) {
	r := newRig()
	w1Exec, w2Exec := twoWorksWithStop(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending, workstate.ExecutionPending}

	res, err := r.restart().Execute(context.Background(), []string{testWorkID, "work-2"})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if got := countOf(r.exec.started, w1Exec); got != 0 {
		t.Fatalf("work-1's stopped execute was started %d times, want never", got)
	}
	if got := countOf(r.exec.started, w2Exec); got != 1 {
		t.Fatalf("work-2's execute was submitted %d times, want once", got)
	}
	if res.Delivered != 1 {
		t.Fatalf("recover delivered %d requests, want work-2's one", res.Delivered)
	}
	if len(res.Failed) != 1 || res.Failed[0].WorkID != testWorkID || res.Failed[0].ExecutionRequestID != w1Exec {
		t.Fatalf("failed %+v, want the probe of work-1", res.Failed)
	}
	if res.Checked != 1 {
		t.Fatalf("checked %d open attempts, want only work-2's; work-1's probe is unacknowledged", res.Checked)
	}
	if got := countOf(r.exec.cancelled, w1Exec); got != 2 {
		t.Fatalf("probes of work-1 %d, want one per pass", got)
	}
	if it := r.itemIn(t, testWorkID, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("work-1 item while its probe is pending: %s, want stopping", it.State)
	}
}

// TestRecoverDeliversHeldWorkAfterTransientFailure checks that a stop held back by a pending probe is answered on a
// later pass: the probe is answered cancelled, the stop completes, and the cancel behind it is then delivered.
func TestRecoverDeliversHeldWorkAfterTransientFailure(t *testing.T) {
	r := newRig()
	w1Exec, _ := twoWorksWithStop(t, r)
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending, workstate.ExecutionCancelled}

	res, err := r.restart().Execute(context.Background(), []string{testWorkID, "work-2"})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if len(res.Failed) != 0 {
		t.Fatalf("failures %+v remain after the transient failure", res.Failed)
	}
	if got := countOf(r.exec.started, w1Exec); got != 0 {
		t.Fatalf("work-1's stopped execute was started %d times, want never", got)
	}
	if got := countOf(r.exec.cancelled, w1Exec); got != 3 {
		t.Fatalf("cancel calls for work-1 %d, want the pending probe, the answered probe and the cancel behind it", got)
	}
	if res.Delivered != 3 {
		t.Fatalf("recover delivered %d requests, want three: work-2's execute, then work-1's probe and cancel", res.Delivered)
	}
	if it := r.itemIn(t, testWorkID, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("work-1 item after the confirmed probe: %s, want stopped", it.State)
	}
}
