package workruntime

import (
	"context"
	"strconv"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// failForGood fails every attempt of the item with the reason, as the reports of Core say it, until its attempts are used up.
func (r *rig) failForGood(t *testing.T, itemID, reason string) {
	t.Helper()
	for range r.st.states[testWorkID].Work.Limits.MaxAttempts {
		r.run(t)
		if _, err := r.results.Execute(context.Background(), ResultRequest{
			WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: r.execOf(t, itemID), Status: workstate.ExecutionFailed, Reason: reason},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if it := r.item(t, itemID); it.State != work.ItemFailed || it.FailureReason != reason {
		t.Fatalf("%s = %s (%s), want failed with the reason", itemID, it.State, it.FailureReason)
	}
}

// TestSiteRetriesAFailedTask (IMPL-119, D-221 item 6): the leased retry_item starts the failed task again under the owner, the same command delivered
// twice starts it once, the next turn runs, and what cannot start again is refused with a code of its own that a repeat answers too.
func TestSiteRetriesAFailedTask(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "lead", "build the report")
	r.failForGood(t, "item-1", "memory_limit")
	p := &fakeProjector{}
	uc := NewSiteCommands(r.st, &fakeJournal{receipts: r.st}, p)
	run := func(id, args string) workstate.CommandAck {
		t.Helper()
		p.leased = []workstate.SiteCommand{siteCmd(id, workbridgev1.OpRetryItem, args)}
		if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return p.acks[len(p.acks)-1]
	}
	at := func() string {
		return `{"itemId":"item-1","expectedRevision":` + strconv.FormatInt(r.item(t, "item-1").Revision, 10) + `}`
	}

	if ack := run("bad", `{"itemId":"item-1"}`); ack.Outcome != workstate.AckRefused || ack.Code != "invalid" {
		t.Fatalf("a retry without a revision: %+v", ack)
	}
	if ack := run("stale", `{"itemId":"item-1","expectedRevision":1}`); ack.Outcome != workstate.AckRefused || ack.Code != "stale_revision" {
		t.Fatalf("a retry of an older revision: %+v", ack)
	}
	args, attempts := at(), len(r.st.states[testWorkID].Attempts)
	if ack := run("retry", args); ack.Outcome != workstate.AckAccepted {
		t.Fatalf("retry: %+v", ack)
	}
	revision := r.item(t, "item-1").Revision
	if ack := run("retry", args); ack.Outcome != workstate.AckAlreadyAccepted || r.item(t, "item-1").Revision != revision {
		t.Fatalf("the same retry again: %+v", ack)
	}
	for range 2 {
		if ack := run("open", at()); ack.Outcome != workstate.AckRefused || ack.Code != work.CodeItemNotFailed {
			t.Fatalf("a retry of an open task: %+v", ack)
		}
	}
	r.run(t)
	if it := r.item(t, "item-1"); it.State != work.ItemRunning || len(r.st.states[testWorkID].Attempts) != attempts+1 {
		t.Fatalf("after the retry %+v", it)
	}
}
