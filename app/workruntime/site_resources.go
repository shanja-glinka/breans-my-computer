package workruntime

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// codeResourcesUnavailable is the refusal of a resource command on a computer that has no scenario of the resources.
const codeResourcesUnavailable = "resources_unavailable"

// codeNotACopy is the refusal of a rebind to a folder that is not a copy of the work.
const codeNotACopy = "not_a_copy"

// WithResources gives the commands of the site the scenario of the resources of a work (IMPL-071, D-143), which the commands of the copy need.
// It returns uc.
func (uc *SiteCommands) WithResources(r *BoxResources) *SiteCommands {
	uc.resources = r
	return uc
}

// resourceCommand runs a command of the resource of a work: the owner takes the copy away or makes it again, checks the folder again, binds it
// again, lifts the block of a terminal or sets the release on finish. A refusal of the conditions is an acknowledgement with the word of the
// reason as its code; a repeat of a command that already has its effect is acknowledged as accepted before. The disk work is done by the
// scenario, not by a transition.
func (uc *SiteCommands) resourceCommand(ctx context.Context, c workstate.SiteCommand, st work.State, ack workstate.CommandAck) (siteAnswer, error) {
	if uc.resources == nil {
		return siteAnswer{ack: refusedAck(ack, codeResourcesUnavailable, errors.New("this computer keeps no resources of works"))}, nil
	}
	refuse := func(word string) (siteAnswer, error) {
		return siteAnswer{ack: refusedAck(ack, word, errors.New(word))}, nil
	}
	accepted := func(already bool) (siteAnswer, error) {
		ack.Outcome = workstate.AckAccepted
		if already {
			ack.Outcome = workstate.AckAlreadyAccepted
		}
		return siteAnswer{ack: ack}, nil
	}
	if c.Op != workbridgev1.OpBoxAutoRelease && c.Op != workbridgev1.OpClearTerminal {
		if err := uc.resources.EnsureRecorded(ctx, c.WorkID); err != nil {
			return siteAnswer{}, err
		}
		reloaded, err := uc.store.Load(ctx, c.WorkID)
		if err != nil {
			return siteAnswer{}, err
		}
		st = reloaded
	}
	if st.Resource == nil && c.Op != workbridgev1.OpClearTerminal {
		return refuse(work.ReleaseNotActive)
	}
	switch c.Op {
	case workbridgev1.OpReleaseBox:
		var a workbridgev1.ReleaseBoxArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if st.Resource.State == work.ResourceReleased {
			return accepted(true)
		}
		word, err := uc.resources.Release(ctx, ReleaseRequest{WorkID: c.WorkID, Origin: threadcore.OriginHuman})
		if err != nil {
			return siteAnswer{}, err
		}
		if word != "" {
			return refuse(word)
		}
	case workbridgev1.OpOpenBox:
		var a workbridgev1.OpenBoxArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if st.Resource.State == work.ResourceActive {
			return accepted(true)
		}
		word, err := uc.resources.Open(ctx, c.WorkID)
		if err != nil {
			return siteAnswer{}, err
		}
		if word != "" {
			return refuse(word)
		}
	case workbridgev1.OpRecheckBox:
		var a workbridgev1.RecheckBoxArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		word, err := uc.resources.Recheck(ctx, c.WorkID)
		if err != nil {
			return siteAnswer{}, err
		}
		if word != "" {
			return refuse(word)
		}
	case workbridgev1.OpRebindBox:
		var a workbridgev1.RebindBoxArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if err := uc.resources.Rebind(ctx, c.WorkID); err != nil {
			if errors.Is(err, ErrFolderGate) {
				return refuse(codeNotACopy)
			}
			return siteAnswer{}, err
		}
	case workbridgev1.OpClearTerminal:
		var a workbridgev1.ClearTerminalArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if _, err := uc.resources.ShellClearUnknown(ctx, c.WorkID); err != nil {
			return siteAnswer{}, err
		}
	case workbridgev1.OpBoxAutoRelease:
		var a workbridgev1.BoxAutoReleaseArgs
		if err := decodeSiteArgs(c.Args, &a); err != nil {
			return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
		}
		if err := uc.resources.SetAutoRelease(ctx, c.WorkID, a.On); err != nil {
			return siteAnswer{}, err
		}
	}
	return accepted(false)
}
