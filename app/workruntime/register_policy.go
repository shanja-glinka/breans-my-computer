package workruntime

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func (uc *RegisterWork) registerPolicy(ctx context.Context, req RegisterWorkRequest) (CommandResult, error) {
	store, ok := uc.store.(workstate.PolicyRegistrationCommandStore)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: policy registration needs durable Core confirmation", work.ErrInvalid)
	}
	c := *req.PolicyChange
	digest, err := hex.DecodeString(strings.TrimPrefix(c.PreviousPolicyDigest, "sha256:"))
	if req.Origin != threadcore.OriginHuman || req.Work.OwnerID == "" || c.PreviousRevision == "" || c.PreviousRevision == req.Work.ConfigRevision || !strings.HasPrefix(c.PreviousPolicyDigest, "sha256:") || err != nil || len(digest) != 32 || c.CooperatorTurnsPerHour < 1 || c.Negative() || req.Work.ConfigRevision == "" {
		return CommandResult{}, fmt.Errorf("%w: a policy revision needs the owner, a fresh revision, the previous revision and policy digest and a positive cap", work.ErrInvalid)
	}
	current, err := uc.store.Load(ctx, req.Work.ID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("load work for policy registration: %w", err)
	}
	expectedCurrentRevision := current.Work.ConfigRevision
	if expectedCurrentRevision == "" {
		return CommandResult{}, fmt.Errorf("%w: policy registration needs an existing work revision", work.ErrInvalid)
	}
	p, err := bind("RegisterServicePolicy", req, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if s.Work.ID == "" || s.Work.LocalOnly || !s.Work.Coop || s.Work.OwnerID != req.Work.OwnerID {
			return s, nil, nil, work.ErrForbidden
		}
		if s.Work.ConfigRevision != expectedCurrentRevision {
			return s, nil, nil, work.ErrConflict
		}
		if expectedCurrentRevision == req.Work.ConfigRevision {
			// A corrected command may retry the refused target revision without changing the Work state again.
			return s, nil, []work.Outgoing{{Kind: outgoingRegister, WorkID: req.Work.ID}}, nil
		}
		w := s.Work
		w.ConfigRevision = req.Work.ConfigRevision
		next, evs, outs, err := s.Reconfigure(work.ReconfigureInput{CommandRef: req.CommandID, Origin: req.Origin, Work: w})
		if err != nil {
			return s, nil, nil, err
		}
		// The revision of the sessions of tasks (IMPL-072, D-148; review of 17 November): Reconfigure starts them anew, since a revision of the
		// assembly may change what the local Work does not hold. This change keeps the assembly and names what it changes, so it is judged here, on
		// the change itself (Reconfigure sees the limits of now only, the change applies when Core confirms it): one that moves at most the memory of
		// a task keeps the sessions going on, and the new values bound the next turn through the policy at the budget. The deadline of a turn is not
		// a limit of the work core (ServicePolicyChange.Apply) and is not in the fingerprint of a session either (workservice.Policy.SessionDigest),
		// so its change, named or reset, keeps the sessions on both sides.
		if s.Work.Limits.SameButMemory(c.Apply(s.Work.Limits)) {
			next.Work.SessionRevision = s.Work.SessionGround()
		}
		return next, evs, append(outs, work.Outgoing{Kind: outgoingRegister, WorkID: req.Work.ID}), nil
	})
	if err != nil {
		return CommandResult{}, err
	}
	apply := func(ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
		return store.ApplyPolicyRegistration(ctx, workID, commandID, fingerprint, expectedCurrentRevision, req.Work.ConfigRevision, c, fn)
	}
	return commitVia(ctx, apply, req.Work.ID, req.CommandID, p)
}
