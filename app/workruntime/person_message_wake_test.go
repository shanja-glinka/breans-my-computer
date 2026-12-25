package workruntime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheOwnersMessageInTheChatWakesTheWaitingCooperator repeats P9 of IMPL-072 (17 November) on the runtime of the computer: in a work of the
// protocol of version 8 the cooperator waits a day for the owner (the wait action), and the owner writes in the chat of the work without the reply
// button, which makes a new root for the representative. The command of the message ends the wait in the same transaction, the message is a kept
// record of the cooperator, and the next schedule starts a turn of the cooperator at once that shows the text (D-148 A5 step 1).
func TestTheOwnersMessageInTheChatWakesTheWaitingCooperator(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	w := coopTeamWork()
	w.Handoff = true
	if res, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w}); err != nil || !res.Receipt.Applied {
		t.Fatalf("register: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
	owner := func(cmdID, itemID, to, text string) {
		t.Helper()
		in := work.AcceptMessageInput{ItemID: itemID, MessageID: "msg-" + cmdID, AuthorID: w.OwnerID, Text: text, AddressedTo: to}
		if res, err := r.command(t, cmdID, w.OwnerID, threadcore.OriginHuman, in); err != nil || !res.Receipt.Applied {
			t.Fatalf("message %s: applied=%v err=%v", cmdID, res.Receipt.Applied, err)
		}
	}
	clock := &stepClock{now: time.Date(2026, 11, 17, 4, 0, 0, 0, time.UTC)}
	// runCooperator schedules the cooperator with the clock of the host (a service participant runs by the hour) and delivers its attempts.
	runCooperator := func() {
		t.Helper()
		if _, err := NewSchedule(r.st, r.ids).WithClock(clock).Execute(ctx, ScheduleRequest{WorkID: testWorkID, Origin: threadcore.OriginSystem, ParticipantID: work.CooperatorID}); err != nil {
			t.Fatalf("schedule the cooperator: %v", err)
		}
		if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
			t.Fatalf("deliver: %+v %v", res.Failed, err)
		}
	}
	owner("c1", "c1", work.CooperatorID, "organise the report")
	runCooperator()
	exec := r.execOf(t, "c1")
	wait := action(t, workbridgev1.Action{Action: workbridgev1.ActionWait, Condition: "the owner answers about the report", ReconsiderAfterSeconds: 24 * 60 * 60})
	if _, err := NewRecordResult(r.st).WithClock(clock).Execute(ctx, ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, wait)}); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "c1"); it.State != work.ItemWaiting || it.WaitReason != work.WaitCondition {
		a := r.attemptOf(t, exec)
		t.Fatalf("the cooperator does not wait: %s/%s %q (attempt %q %q)", it.State, it.WaitReason, it.FailureReason, a.RefusalCode, a.FailureReason)
	}
	attempts := len(r.st.states[testWorkID].Attempts)

	owner("r2", "r2", "", "keep docs/summary.md and drop out/report.md")
	if it := r.item(t, "c1"); it.State != work.ItemReady || it.ReconsiderAtMs != 0 {
		t.Fatalf("the wait of the cooperator stays after the owner wrote: %s/%s at %d", it.State, it.WaitReason, it.ReconsiderAtMs)
	}
	if it := r.item(t, "r2"); it.AssigneeID != w.RepresentativeID {
		t.Fatalf("the message went to %q, not to the representative", it.AssigneeID)
	}
	clock.now = clock.now.Add(time.Minute)
	runCooperator()
	st := r.st.states[testWorkID]
	if len(st.Attempts) == attempts {
		t.Fatal("no turn of the cooperator started after the message of the owner")
	}
	shown := false
	for _, a := range st.Attempts[attempts:] {
		if a.ParticipantID == work.CooperatorID && strings.Contains(a.Snapshot.Context, "> keep docs/summary.md and drop out/report.md") && strings.Contains(a.Snapshot.Context, "person_message") {
			shown = true
		}
	}
	if !shown {
		t.Fatalf("the turn of the cooperator does not show the message of the owner: %+v", st.Attempts[attempts:])
	}
}
