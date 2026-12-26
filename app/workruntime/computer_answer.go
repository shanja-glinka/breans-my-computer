package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// computerAnswerInput decodes what became of a request the lead handed over to the agent of the computer (D-241).
func computerAnswerInput(c workstate.SiteCommand) (work.ComputerAnswerInput, error) {
	var a workbridgev1.ComputerAnswerArgs
	if err := decodeSiteArgs(c.Args, &a); err != nil {
		return work.ComputerAnswerInput{}, err
	}
	// The id of the command is the id of the request, so an answer told again meets its receipt.
	if !a.Valid() || c.CommandID != a.CommandID() {
		return work.ComputerAnswerInput{}, invalidSite("the answer of the computer is out of its contract")
	}
	ref := sitePrefix + c.CommandID
	return work.ComputerAnswerInput{
		CommandRef: ref, Origin: threadcore.OriginSystem, HandoffID: a.HandoffID, ItemID: workids.ItemID(ref), SourceItemID: a.ItemID,
		State: work.ComputerAnswerState(a.State), Title: a.Title, Answer: a.Answer,
	}, nil
}

// applyComputerAnswer gives the lead the answer as a record of the platform, never as a message of the owner.
func (uc *SiteCommands) applyComputerAnswer(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	in, err := computerAnswerInput(c)
	if err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	p, err := bind("ComputerAnswer", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.AcceptComputerAnswer(in)
	})
	if err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	res, err := commit(ctx, uc.store, c.WorkID, in.CommandRef, p.settle(settleEnv{ref: in.CommandRef, origin: threadcore.OriginSystem, nowMs: nowMs(uc.command.clock)}))
	return ackSiteResult(ack, res, err)
}
