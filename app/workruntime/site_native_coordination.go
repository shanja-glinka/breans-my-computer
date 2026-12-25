package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// applyNativeDelegate records the ordinary participant as author, using the existing atomic site receipt.
func (uc *SiteCommands) applyNativeDelegate(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	var a workbridgev1.NativeDelegateArgs
	if err := decodeSiteArgs(c.Args, &a); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	ref := sitePrefix + c.CommandID
	delegation := work.LocalDelegationInput{
		CommandRef: ref, ActorID: a.ActorID, ParentID: a.ParentItemID, ExpectedRevision: a.ExpectedRevision,
		Part: work.DelegatePart{ChildItemID: workids.ItemID(ref), TargetID: a.TargetID, Role: a.TargetRole, Goal: a.Goal},
	}
	in := work.ManagedDelegationInput{
		LocalDelegationInput: delegation,
		Revision:             a.Revision, ActorAgentID: a.ActorAgentID, ActorRole: a.ActorRole, TargetAgentID: a.TargetAgentID,
	}
	p, err := bind("NativeManagedDelegation", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if uc.command.clock == nil || !uc.command.clock.Now().Before(c.NativeNotAfter) {
			return s, nil, nil, invalidSite("native Work coordination grant deadline is missing or ended")
		}
		return s.DelegateManaged(in)
	})
	if err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	res, err := commit(ctx, uc.store, c.WorkID, ref, p.settle(settleEnv{ref: ref, origin: threadcore.OriginAgent}))
	return ackSiteResult(ack, res, err)
}
