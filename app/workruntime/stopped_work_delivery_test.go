package workruntime

import (
	"context"
	"fmt"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestNoProjectTurnEscapesBeforeTheNextStopSweep(t *testing.T) {
	ctx := t.Context()
	r := newRig()
	w := testWork()
	w.OwnerID, w.Coop, w.Limits.MaxParallelPerParticipant = "human", true, 40
	w.Participants = append(w.Participants, work.Participant{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator})
	if res, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "register", Origin: threadcore.OriginSystem, Work: w}); err != nil || !res.Receipt.Applied {
		t.Fatalf("register: %v", err)
	}
	r.confirmRegistrations(t)
	r.send(t, "open", "open", "alice", "/проект")
	for i := range 39 {
		r.send(t, fmt.Sprintf("m%02d", i), fmt.Sprintf("item-%02d", i), "alice", "/проект обсудить\nDiscuss scope")
	}
	r.schedule(t)
	r.send(t, "halt", "halt", "alice", "/проект стоп")
	state := r.st.states[testWorkID]
	running := 0
	for _, it := range state.Items {
		if it.State == work.ItemRunning && state.ExecutionStopped(it.ID) {
			running++
		}
	}
	if state.Stopped() || state.Project == nil || !state.Project.Paused || running < 40-work.MaxStopsPerStep {
		t.Fatalf("expected unswept attempts in a paused project, running=%d", running)
	}
	for range 4 {
		if _, err := r.deliver.Execute(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.exec.started) != 0 {
		t.Fatalf("started attempts despite project pause: %v", r.exec.started)
	}
	for _, a := range r.st.states[testWorkID].Attempts {
		if a.Outcome == work.OutcomeOpen {
			t.Fatalf("attempt %s was never cancelled", a.ExecutionRequestID)
		}
	}
	r.send(t, "status", "status", "alice", "/проект статус")
	r.schedule(t)
	if _, err := r.deliver.Execute(ctx); err != nil || len(r.exec.started) != 2 {
		t.Fatalf("owner stop and status must remain available, started=%v err=%v", r.exec.started, err)
	}
}

// TestNoTurnOfAStoppedWorkStarts (review of the stop of a work, 17 November): 40 tasks run with execute requests not yet delivered, the owner
// stops the whole work, whose first portion reaches only MaxStopsPerStep of them, and the outbox is delivered before any tick. No execute request
// is started: the delivery stops the items the portion did not reach as Stop stops one, and every attempt ends the way a stopping attempt does.
func TestNoTurnOfAStoppedWorkStarts(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	w := testWork()
	w.Limits.MaxParallelPerParticipant = 40
	if res, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: w}); err != nil || !res.Receipt.Applied {
		t.Fatalf("register: %v", err)
	}
	r.confirmRegistrations(t)
	for i := range 40 {
		r.send(t, fmt.Sprintf("m%02d", i), fmt.Sprintf("item-%02d", i), "alice", "task")
	}
	r.schedule(t)
	running := 0
	for _, it := range r.st.states[testWorkID].Items {
		if it.State == work.ItemRunning {
			running++
		}
	}
	if running != 40 || len(r.exec.started) != 0 {
		t.Fatalf("%d running, %d started before the stop", running, len(r.exec.started))
	}
	if _, err := r.command(t, "stop-work", "owner", threadcore.OriginHuman, work.StopWorkInput{ActorID: "owner"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if left := r.st.states[testWorkID]; !left.Stopped() || running-work.MaxStopsPerStep <= 0 {
		t.Fatal("the stop did not leave running items to the delivery")
	}
	for range 4 {
		if _, err := r.deliver.Execute(ctx); err != nil {
			t.Fatalf("deliver: %v", err)
		}
	}
	if len(r.exec.started) != 0 {
		t.Fatalf("turns of a stopped work started: %v", r.exec.started)
	}
	st := r.st.states[testWorkID]
	for _, a := range st.Attempts {
		if a.Outcome == work.OutcomeOpen {
			t.Fatalf("attempt %s of a stopped work is still open", a.ExecutionRequestID)
		}
	}
	for _, it := range st.Items {
		if it.State != work.ItemStopped {
			t.Fatalf("item %s of a stopped work is %s", it.ID, it.State)
		}
	}
}
