package workruntime

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestSiteStopsTheWholeWork (IMPL-072, P9 of 17 November): the leased stop_work Core queues when the owner deletes the conversation of a work runs
// under the owner and stops the work on the computer. The running turn gets its cancel request, nothing is due any more, a tick and a schedule
// start nothing, the same command again is acknowledged as already accepted, and arguments other than the empty object are refused.
func TestSiteStopsTheWholeWork(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.registerTeamWork(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	p := &fakeProjector{}
	uc := NewSiteCommands(r.st, &fakeJournal{receipts: r.st}, p)
	run := func(id, args string) workstate.CommandAck {
		t.Helper()
		p.leased = []workstate.SiteCommand{siteCmd(id, workbridgev1.OpStopWork, args)}
		if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return p.acks[len(p.acks)-1]
	}
	if ack := run("stop-bad", `{"itemId":"x"}`); ack.Outcome != workstate.AckRefused || r.st.states[testWorkID].Stopped() {
		t.Fatalf("stop with arguments: %+v", ack)
	}
	if ack := run("stop-1", `{}`); ack.Outcome != workstate.AckAccepted {
		t.Fatalf("stop: %+v", ack)
	}
	st := r.st.states[testWorkID]
	if !st.Stopped() {
		t.Fatal("the work runs on after stop_work")
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopping {
		t.Fatalf("the running turn is %s, want stopping", it.State)
	}
	cancels := 0
	for _, pend := range r.pending(t) {
		if pend.Outgoing.Kind == work.OutgoingCancel {
			cancels++
		}
	}
	if cancels != 1 {
		t.Fatalf("%d cancel requests for the running turn", cancels)
	}
	if ack := run("stop-1", `{}`); ack.Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("the same stop again: %+v", ack)
	}
	clock := &stepClock{now: time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)}
	if res, err := NewTick(r.st, r.ids, clock).Execute(ctx, testWorkID); err != nil || res.Receipt.Applied {
		t.Fatalf("a tick of a stopped work: applied=%v err=%v", res.Receipt.Applied, err)
	}
	attempts := len(r.st.states[testWorkID].Attempts)
	r.schedule(t)
	if len(r.st.states[testWorkID].Attempts) != attempts {
		t.Fatal("a schedule of a stopped work started a turn")
	}
}
