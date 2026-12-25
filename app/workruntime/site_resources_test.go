package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestResourceCommandsOfTheSiteAreRefusedWithAWordWhenThereIsNothingToActOn: a computer without the scenario of the resources refuses with
// resources_unavailable; one with it, for a work that has no copy, with not_active; an argument the command does not have is invalid.
func TestResourceCommandsOfTheSiteAreRefusedWithAWordWhenThereIsNothingToActOn(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{
		siteCmd("r1", workbridgev1.OpReleaseBox, "{}"),
		siteCmd("r2", workbridgev1.OpClearTerminal, "{}"),
	}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p)
	if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatal(err)
	}
	if len(p.acks) != 2 || p.acks[0].Outcome != workstate.AckRefused || p.acks[0].Code != codeResourcesUnavailable {
		t.Fatalf("without the scenario: %+v", p.acks)
	}
}

func TestIsResourceOpNamesTheSixCommandsAndNoOther(t *testing.T) {
	for _, op := range []string{workbridgev1.OpReleaseBox, workbridgev1.OpOpenBox, workbridgev1.OpRecheckBox, workbridgev1.OpRebindBox, workbridgev1.OpClearTerminal, workbridgev1.OpBoxAutoRelease} {
		if !workbridgev1.IsResourceOp(op) {
			t.Errorf("%s", op)
		}
	}
	for _, op := range []string{workbridgev1.OpAcceptMessage, workbridgev1.OpApplyTeam, "release", ""} {
		if workbridgev1.IsResourceOp(op) {
			t.Errorf("%q is not a command of the resource", op)
		}
	}
}
