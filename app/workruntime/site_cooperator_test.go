package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// registerTeamWork registers coopTeamWork, the team with its cooperator, and confirms the registration.
func (r *rig) registerTeamWork(t *testing.T) {
	t.Helper()
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: coopTeamWork()})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register team work: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
}

// TestSitePausesAndResumesTheCooperator (IMPL-069 item 2): the leased pause_cooperator runs under the owner, pauses the
// cooperator with the mark of the owner and is acknowledged accepted; a second pause and a resume of a cooperator that runs are
// refused with codes of their own, the resume ends the pause, and arguments other than the empty object are refused first.
func TestSitePausesAndResumesTheCooperator(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.registerTeamWork(t)
	p := &fakeProjector{}
	uc := NewSiteCommands(r.st, &fakeJournal{receipts: r.st}, p)
	run := func(id, op, args string) workstate.CommandAck {
		t.Helper()
		p.leased = []workstate.SiteCommand{siteCmd(id, op, args)}
		if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return p.acks[len(p.acks)-1]
	}
	progress := func() *work.CoopProgress { return r.st.states[testWorkID].Progress }

	if ack := run("res-0", workbridgev1.OpResumeCooperator, `{}`); ack.Outcome != workstate.AckRefused || ack.Code != work.CodeNotPaused {
		t.Fatalf("resume of a running cooperator: %+v", ack)
	}
	if ack := run("pause-bad", workbridgev1.OpPauseCooperator, `{"itemId":"x"}`); ack.Outcome != workstate.AckRefused || ack.Code != "invalid" || progress() != nil {
		t.Fatalf("pause with arguments: %+v %+v", ack, progress())
	}
	if ack := run("pause-1", workbridgev1.OpPauseCooperator, `{}`); ack.Outcome != workstate.AckAccepted {
		t.Fatalf("pause: %+v", ack)
	}
	if pr := progress(); pr == nil || !pr.Paused || !pr.OwnerPaused {
		t.Fatalf("progress after the pause = %+v", pr)
	}
	if ack := run("pause-1", workbridgev1.OpPauseCooperator, `{}`); ack.Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("the same pause again: %+v", ack)
	}
	if ack := run("pause-2", workbridgev1.OpPauseCooperator, `{}`); ack.Outcome != workstate.AckRefused || ack.Code != work.CodeAlreadyPaused {
		t.Fatalf("a second pause: %+v", ack)
	}
	if ack := run("res-1", workbridgev1.OpResumeCooperator, `{}`); ack.Outcome != workstate.AckAccepted {
		t.Fatalf("resume: %+v", ack)
	}
	if pr := progress(); pr == nil || pr.Paused || pr.OwnerPaused || pr.Idle != 0 {
		t.Fatalf("progress after the resume = %+v", pr)
	}
	if ack := run("res-2", workbridgev1.OpResumeCooperator, `{}`); ack.Outcome != workstate.AckRefused || ack.Code != work.CodeNotPaused {
		t.Fatalf("a second resume: %+v", ack)
	}
}

// TestPauseCooperatorIsTheOwnersOnly: a command of anyone but the owner, the cooperator included, is refused and the
// cooperator keeps running; the owner pauses it through the same command path.
func TestPauseCooperatorIsTheOwnersOnly(t *testing.T) {
	r := newRig()
	r.registerTeamWork(t)
	owner := r.st.states[testWorkID].Work.OwnerID
	for _, actor := range []string{"alice", work.CooperatorID} {
		if _, err := r.command(t, "pause-"+actor, actor, threadcore.OriginHuman, work.PauseCooperatorInput{}); !errors.Is(err, work.ErrForbidden) {
			t.Fatalf("pause by %s: %v, want forbidden", actor, err)
		}
	}
	if pr := r.st.states[testWorkID].Progress; pr != nil && pr.Paused {
		t.Fatalf("a refused pause paused the cooperator: %+v", pr)
	}
	if _, err := r.command(t, "pause-owner", owner, threadcore.OriginHuman, work.PauseCooperatorInput{}); err != nil {
		t.Fatalf("pause by the owner: %v", err)
	}
	if _, err := r.command(t, "resume-alice", "alice", threadcore.OriginHuman, work.ResumeCooperatorInput{}); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("resume by a participant: %v, want forbidden", err)
	}
	if pr := r.st.states[testWorkID].Progress; pr == nil || !pr.OwnerPaused {
		t.Fatalf("progress = %+v, want the pause of the owner kept", pr)
	}
}

// TestSiteCooperatorOpsDecodeTheEmptyObject: the arguments Core stores for both operations are the empty object, and absent
// arguments are the same; a member is refused.
func TestSiteCooperatorOpsDecodeTheEmptyObject(t *testing.T) {
	raw, err := json.Marshal(workbridgev1.PauseCooperatorArgs{})
	if err != nil || string(raw) != `{}` {
		t.Fatalf("encoding = %s, %v", raw, err)
	}
	for _, args := range []json.RawMessage{raw, nil, json.RawMessage("null")} {
		if got, err := siteInput(workbridgev1.OpPauseCooperator, sitePrefix+"c", args); err != nil || got != (work.PauseCooperatorInput{}) {
			t.Fatalf("pause_cooperator with %s = %+v, %v", args, got, err)
		}
		if got, err := siteInput(workbridgev1.OpResumeCooperator, sitePrefix+"c", args); err != nil || got != (work.ResumeCooperatorInput{}) {
			t.Fatalf("resume_cooperator with %s = %+v, %v", args, got, err)
		}
	}
	for _, op := range []string{workbridgev1.OpPauseCooperator, workbridgev1.OpResumeCooperator} {
		if _, err := siteInput(op, sitePrefix+"c", json.RawMessage(`{"actorId":"alice"}`)); !errors.Is(err, work.ErrInvalid) {
			t.Fatalf("%s naming an actor: %v, want invalid", op, err)
		}
	}
}
