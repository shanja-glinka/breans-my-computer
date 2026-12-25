package workruntime

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// codeTeamUnsupported is the refusal of OpApplyTeam on a computer whose core is not wired to register an assembly revision.
const codeTeamUnsupported = "unsupported"

// applyTeam applies the owner's site command apply_team (IMPL-070, D-133): the work is registered again with the assembly
// revision the command names, through the durable path of a re-registration ([RegisterAssembly], AFD A3). The participants,
// their roles and the review policy become those of the new revision; the limits of the service policy, the folder, the
// items, the counters and the history stay. An attempt scheduled before keeps its snapshot and ends under the old revision;
// what is started next is admitted by Core under the new one, so it reads the new texts of the roles and of the pool.
//
// The core refuses the change when it would take the ground from under an unfinished task: its participant is gone, its
// agent, its role or the role that reviews it changed (work.State.Reconfigure). That is conflict, and the work stays as it
// is.
//
// Every command goes through the registration, also one for the revision the work already stands on: a repeat of a command
// replays its registration and stores the tools of the roles again (a store of the tools that failed after the registration
// was committed is finished by the repeat), and another command for the same revision is registered under its own reference,
// so Core finds the event that completes it. Neither moves the work.
func (uc *SiteCommands) applyTeam(ctx context.Context, c workstate.SiteCommand, st work.State, ack workstate.CommandAck) (siteAnswer, error) {
	var a workbridgev1.ApplyTeamArgs
	if err := decodeSiteArgs(c.Args, &a); err != nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	}
	if !a.Valid() {
		return siteAnswer{ack: refusedAck(ack, "invalid", invalidSite("the assembly revision must be named"))}, nil
	}
	if uc.team == nil {
		return siteAnswer{ack: refusedAck(ack, codeTeamUnsupported, invalidSite("this computer cannot register an assembly revision"))}, nil
	}
	res, err := uc.team.Execute(ctx, RegisterAssemblyRequest{
		WorkID: st.Work.ID, CommandID: sitePrefix + c.CommandID, OwnerID: st.Work.OwnerID, Revision: a.AssemblyRevisionID,
		MaxParallel: st.Work.Limits.MaxParallelPerParticipant, MaxAttempts: st.Work.Limits.MaxAttempts,
	})
	if err != nil {
		if errors.Is(err, workstate.ErrFingerprintMismatch) || errors.Is(err, work.ErrConflict) || errors.Is(err, work.ErrInvalidTransition) || errors.Is(err, work.ErrInvalid) {
			return siteAnswer{ack: refusedAck(ack, "conflict", err)}, nil
		}
		if code, ok := workstate.RefusalCode(err); ok {
			return siteAnswer{ack: refusedAck(ack, code, err)}, nil
		}
		// Core not reachable for the revision, or a store that failed: the command stays leased and is applied again later.
		return siteAnswer{hold: true}, nil
	}
	if res.Receipt.Replayed {
		ack.Outcome = workstate.AckAlreadyAccepted
		return siteAnswer{ack: ack}, nil
	}
	ack.Outcome = workstate.AckAccepted
	return siteAnswer{ack: ack}, nil
}
