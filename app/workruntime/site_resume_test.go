package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// heldByTheProvider registers the test work, runs item-1 and records the limit of the provider for its attempt, so the
// work is held until 15:40 (OQ-34). It returns the rig with the hold standing.
func heldByTheProvider(t *testing.T) *rig {
	t.Helper()
	r := newRig()
	r.results.WithClock(&stepClock{now: time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC)})
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	if _, err := r.deliver.Execute(context.Background()); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	rep := workstate.ExecutionReport{ExecutionRequestID: r.execID(t), Status: workstate.ExecutionFailed, Reason: "provider_limit:2026-11-05T15:40:00Z"}
	if _, err := r.results.Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: rep}); err != nil {
		t.Fatalf("the limit: %v", err)
	}
	if h := r.st.states[testWorkID].Hold; h == nil || h.Reason != work.WorkHoldProviderLimit {
		t.Fatalf("hold = %+v, want the limit of the provider", h)
	}
	return r
}

// TestSiteResumeWorkLiftsTheHoldOfTheProviderLimit is "Continue now" of the owner (OQ-34) on the site path: the leased
// resume_work runs under the owner, lifts the hold before its time and is acknowledged accepted; delivered again it is a
// receipt replay. Arguments other than the empty object are refused before the work is touched.
func TestSiteResumeWorkLiftsTheHoldOfTheProviderLimit(t *testing.T) {
	ctx := context.Background()
	r := heldByTheProvider(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{siteCmd("resume-1", workbridgev1.OpResumeWork, `{"itemId":"item-1"}`)}}
	uc := NewSiteCommands(r.st, &fakeJournal{receipts: r.st}, p)
	if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("resume with arguments: %v", err)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckRefused || p.acks[0].Code != "invalid" || r.st.states[testWorkID].Hold == nil {
		t.Fatalf("resume with arguments: acks %+v, hold %+v; want refused and the hold kept", p.acks, r.st.states[testWorkID].Hold)
	}
	p.leased = []workstate.SiteCommand{siteCmd("resume-2", workbridgev1.OpResumeWork, `{}`)}
	if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if len(p.acks) != 2 || p.acks[1].Outcome != workstate.AckAccepted || r.st.states[testWorkID].Hold != nil {
		t.Fatalf("resume: acks %+v, hold %+v; want accepted and no hold", p.acks, r.st.states[testWorkID].Hold)
	}
	if it := r.item(t, "item-1"); it.Attempts != 0 || it.State != work.ItemWaiting {
		t.Fatalf("item after the resume = %+v: the reconciliation of the member's turn is never skipped", it)
	}
	p.leased = []workstate.SiteCommand{siteCmd("resume-2", workbridgev1.OpResumeWork, `{}`)}
	if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("resume again: %v", err)
	}
	if len(p.acks) != 3 || p.acks[2].Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("resume again: acks %+v, want already accepted", p.acks)
	}
}

// TestResumeWorkIsTheOwnersOnly: a command of anyone but the owner, a participant of the work included, is refused and the
// hold stands; the owner lifts it through the same command path.
func TestResumeWorkIsTheOwnersOnly(t *testing.T) {
	r := heldByTheProvider(t)
	owner := r.st.states[testWorkID].Work.OwnerID
	if _, err := r.command(t, "resume-alice", "alice", threadcore.OriginHuman, work.ResumeWorkInput{}); !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("resume by a participant: %v, want forbidden", err)
	}
	if r.st.states[testWorkID].Hold == nil {
		t.Fatal("a refused resume lifted the hold")
	}
	if _, err := r.command(t, "resume-owner", owner, threadcore.OriginHuman, work.ResumeWorkInput{}); err != nil {
		t.Fatalf("resume by the owner: %v", err)
	}
	if r.st.states[testWorkID].Hold != nil {
		t.Fatal("the resume of the owner left the hold")
	}
}

// TestSiteResumeWorkDecodesTheEmptyObject: the arguments Core will store for resume_work are the empty object, and
// absent arguments are the same; a member is refused as for every operation.
func TestSiteResumeWorkDecodesTheEmptyObject(t *testing.T) {
	raw, err := json.Marshal(workbridgev1.ResumeWorkArgs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []json.RawMessage{raw, nil, json.RawMessage("null")} {
		got, err := siteInput(workbridgev1.OpResumeWork, sitePrefix+"cmd-1", args)
		if err != nil || got != (work.ResumeWorkInput{}) {
			t.Fatalf("resume_work with %s = %+v, %v", args, got, err)
		}
	}
	if _, err := siteInput(workbridgev1.OpResumeWork, sitePrefix+"cmd-1", json.RawMessage(`{"actorId":"alice"}`)); !errors.Is(err, work.ErrInvalid) {
		t.Fatalf("resume_work naming an actor: %v, want invalid", err)
	}
}

// TestSiteResumeWorkOfAWorkNotHeldIsRefusedNotHeld: "Continue now" on a work that is not held (OQ-34) is refused with the
// code not_held and a reason the owner reads, instead of a command that stays delivered or is shown as applied; delivered
// again under the same command id it is the stored refusal with the same code, and the journal does not move.
func TestSiteResumeWorkOfAWorkNotHeldIsRefusedNotHeld(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.register(t)
	seq := r.st.states[testWorkID].NextSeq
	p := &fakeProjector{}
	uc := NewSiteCommands(r.st, &fakeJournal{receipts: r.st}, p)
	for round := range 2 {
		p.leased = []workstate.SiteCommand{siteCmd("resume-1", workbridgev1.OpResumeWork, `{}`)}
		if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		ack := p.acks[len(p.acks)-1]
		if len(p.acks) != round+1 || ack.Outcome != workstate.AckRefused || ack.Code != work.CodeNotHeld || !strings.Contains(ack.Reason, "not held") {
			t.Fatalf("round %d: acks %+v, want refused not_held with its reason", round, p.acks)
		}
	}
	if st := r.st.states[testWorkID]; st.Hold != nil || st.NextSeq != seq {
		t.Fatalf("a refused resume changed the work: hold %+v, seq %d -> %d", st.Hold, seq, st.NextSeq)
	}
}
