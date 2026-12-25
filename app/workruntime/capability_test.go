package workruntime

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestPendingReasonOfTheExecutorIsShownInTheDeliveryFailure checks B4 item 14 on the local side: a submit that Core holds
// because the computer lacks a capability stays in the outbox, the attempt stays open, and the delivery failure names the
// reason, so the serve log and a caller of Deliver show "capability_missing:<id>".
func TestPendingReasonOfTheExecutorIsShownInTheDeliveryFailure(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	r.exec.startStatus = workstate.ExecutionPending
	r.exec.reason = "capability_missing:workspace.write"

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Err, "capability_missing:workspace.write") {
		t.Fatalf("deliver: failed=%+v err=%v", res.Failed, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemRunning {
		t.Fatalf("item is %s, want running: the attempt stays open while Core holds it", it.State)
	}
	if len(r.pending(t)) != 1 {
		t.Fatalf("the execute request left the outbox: %d pending", len(r.pending(t)))
	}

	// The computer announces the capability: the same request is accepted and the attempt runs.
	r.exec.startStatus = ""
	delete(r.exec.known, r.execOf(t, "item-1"))
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("second deliver: failed=%+v err=%v", res.Failed, err)
	}
	if len(r.pending(t)) != 0 {
		t.Fatal("the accepted request stayed in the outbox")
	}
}

// heldExecutor holds every submit the way the bridge does for a computer without a capability: an error that wraps
// ErrNotAccepted and names the status and the reason of Core.
type heldExecutor struct {
	*fakeExecutor
	reason string
}

// Start holds the submit.
func (h *heldExecutor) Start(_ context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	if h.reason == "" {
		return h.fakeExecutor.Start(context.Background(), req)
	}
	return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: %w (waiting_capability %s)", req.ExecutionRequestID, workstate.ErrNotAccepted, h.reason)
}

// TestDeliveryNotesTheReasonTheExecutorHolds checks that the capability reason of a held submit is kept in the notes,
// whether it comes in the error of the bridge or in a pending report, and is forgotten once the executor accepts it.
func TestDeliveryNotesTheReasonTheExecutorHolds(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	notes := NewNotes()
	held := &heldExecutor{fakeExecutor: r.exec, reason: "capability_missing:workspace.write"}
	deliver := NewDeliver(r.st, r.box, r.registrar, held, r.results).WithNotes(notes)

	if res, err := deliver.Execute(context.Background()); err != nil || len(res.Failed) != 1 {
		t.Fatalf("deliver: %+v %v", res.Failed, err)
	}
	if got := notes.Reason(exec); got != "capability_missing:workspace.write" {
		t.Fatalf("note from the error = %q", got)
	}

	held.reason = ""
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, "capability_missing:mcp:devops:logs.read"
	if _, err := deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := notes.Reason(exec); got != "capability_missing:mcp:devops:logs.read" {
		t.Fatalf("note from the pending report = %q", got)
	}

	r.exec.startStatus = ""
	delete(r.exec.known, exec)
	if res, err := deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("accepted deliver: %+v %v", res.Failed, err)
	}
	if got := notes.Reason(exec); got != "" {
		t.Fatalf("the note stayed after the executor accepted the request: %q", got)
	}
	if (*Notes)(nil).Reason(exec) != "" {
		t.Fatal("a nil set of notes returned a reason")
	}
}
