package workruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// holdReceipts counts the receipts of the changes of a hold that the store kept.
func holdReceipts(r *rig) int {
	n := 0
	for key := range r.st.receipts {
		if strings.Contains(key, "\x00hold:") {
			n++
		}
	}
	return n
}

// TestHeldSubmitIsRecordedInTheWork checks B4 item 14: the reason Core holds an attempt is a fact of the work, kept in its
// state and its journal and not in memory. It is recorded once, survives a restart of the process, follows a change of the
// reason, and is released when the executor accepts the request.
func TestHeldSubmitIsRecordedInTheWork(t *testing.T) {
	const first, second = "capability_missing:mcp:devops:cron.list", "capability_missing:workspace.write"
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, first
	before := r.item(t, "item-1")
	seq := r.st.states[testWorkID].NextSeq

	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 1 {
		t.Fatalf("held pass: %+v %v", res.Failed, err)
	}
	got := r.item(t, "item-1")
	if got.State != work.ItemRunning || got.WaitReason != "" || got.WaitDetail != first || got.Revision != before.Revision+1 {
		t.Fatalf("item after the hold = %+v, want running with the reason", got)
	}
	if holdReceipts(r) != 1 || r.st.states[testWorkID].NextSeq != seq+1 {
		t.Fatalf("receipts %d, journal advanced %d, want one hold and one event", holdReceipts(r), r.st.states[testWorkID].NextSeq-seq)
	}

	// The same pass again, and the same pass in a new process without memory, write nothing.
	applies := r.st.applies
	fresh := NewDeliver(r.st, r.box, r.registrar, r.exec, r.results)
	for _, d := range []*Deliver{r.deliver, fresh} {
		if _, err := d.Execute(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if r.st.applies != applies || r.item(t, "item-1").WaitDetail != first || r.item(t, "item-1").Revision != got.Revision {
		t.Fatalf("a repeated pass wrote: applies %d -> %d, item %+v", applies, r.st.applies, r.item(t, "item-1"))
	}
	// Notes are not needed to read the reason: the state of a process that has never seen the held pass has it.
	if NewNotes().Reason(exec) != "" || r.item(t, "item-1").WaitDetail == "" {
		t.Fatalf("the reason is not in the work")
	}

	// A change of the reason is a new fact; the first reason again after it is one more, not a replay.
	r.exec.reason = second
	delete(r.exec.known, exec) // the fake executor remembers its first answer
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.item(t, "item-1").WaitDetail; got != second {
		t.Fatalf("detail after the change = %q, want %q", got, second)
	}
	r.exec.reason = first
	delete(r.exec.known, exec)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.item(t, "item-1").WaitDetail; got != first || holdReceipts(r) != 3 {
		t.Fatalf("detail after the flap = %q, receipts %d, want %q and 3", got, holdReceipts(r), first)
	}

	// The executor accepts the request: the reason is released, the attempt goes on.
	r.exec.startStatus = ""
	delete(r.exec.known, exec)
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("accepted pass: %+v %v", res.Failed, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemRunning || it.WaitDetail != "" {
		t.Fatalf("item after the acceptance = %+v, want running without a reason", it)
	}
	applies = r.st.applies
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.st.applies != applies {
		t.Fatalf("a pass after the acceptance wrote")
	}
}

// TestHeldSubmitWithoutACapabilityReasonWritesNothing: a pending answer whose reason is not a capability is not a fact
// the work keeps.
func TestHeldSubmitWithoutACapabilityReasonWritesNothing(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, "host_busy"
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-1"); it.WaitDetail != "" || holdReceipts(r) != 0 {
		t.Fatalf("item %+v, hold receipts %d, want none", it, holdReceipts(r))
	}
}

// TestHoldEndsWhenTheAttemptEnds: the final report of the attempt clears the reason it was held with.
func TestHoldEndsWhenTheAttemptEnds(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, "capability_missing:workspace.write"
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.item(t, "item-1").WaitDetail == "" {
		t.Fatal("the reason was not recorded")
	}
	if _, err := r.results.Execute(context.Background(), ResultRequest{
		WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionFailed, Reason: "boom"},
	}); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-1"); it.WaitDetail != "" {
		t.Fatalf("item after the failure = %+v, want no reason", it)
	}
}
