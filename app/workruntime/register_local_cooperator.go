package workruntime

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// LocalCooperatorChange selects the ordinary team member who coordinates an existing local Work.
type LocalCooperatorChange struct {
	PreviousRevision string
	ParticipantID    string
}

func (uc *RegisterWork) registerLocalCooperator(ctx context.Context, req RegisterWorkRequest) (CommandResult, error) {
	store, ok := uc.store.(workstate.LocalCooperatorRegistrationStore)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: local cooperator registration needs durable revision history", work.ErrInvalid)
	}
	change := *req.LocalCooperator
	revision := req.Work.ConfigRevision
	if req.Origin != threadcore.OriginHuman || req.Work.OwnerID == "" || invalidPostingActor(change.ParticipantID) ||
		change.PreviousRevision == "" || revision == "" || change.PreviousRevision == revision {
		return CommandResult{}, fmt.Errorf("%w: a local cooperator change needs the owner, an ordinary participant and distinct revisions", work.ErrInvalid)
	}
	p, err := bind("RegisterLocalCooperator", req, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if !s.Work.LocalOnly || s.Work.OwnerID != req.Work.OwnerID {
			return s, nil, nil, work.ErrForbidden
		}
		if s.Work.ConfigRevision != change.PreviousRevision {
			return s, nil, nil, work.ErrStaleRevision
		}
		w := s.Work
		w.ConfigRevision = revision
		w.LocalCooperatorID = change.ParticipantID
		next, events, out, err := s.Reconfigure(work.ReconfigureInput{CommandRef: req.CommandID, Origin: req.Origin, Work: w})
		if err != nil {
			return s, nil, nil, err
		}
		// Participant identities, tools and task context stay on their existing revision.
		next.Work.SessionRevision = s.Work.SessionGround()
		return next, events, out, nil
	})
	if err != nil {
		return CommandResult{}, err
	}
	apply := func(ctx context.Context, id, commandID, fingerprint string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
		return store.ApplyLocalCooperatorRegistration(ctx, id, commandID, fingerprint, revision, fn)
	}
	return commitVia(ctx, apply, req.Work.ID, req.CommandID, p)
}
