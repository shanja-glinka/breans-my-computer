package workruntime

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// RegisterWorkRequest registers the configuration of one work under the command id.
//
// Reconfigure lets the request carry a new revision of a work that is registered already: the work then takes the new
// configuration (work.State.Reconfigure) and the attempts scheduled before keep their frozen snapshot. Without it
// another configuration under the same work id is a conflict. FolderToken and FolderMode name the work folder of an
// assembly registration inside the fingerprint, so the same command id with another folder or mode is a conflict and
// never a replay; the token is a keyed hash and the receipt holds no path. A request without a folder token and with
// the folder mode none or empty fingerprints as it did before folders existed.
type RegisterWorkRequest struct {
	Trial       work.TeamTrial
	CommandID   string
	Origin      threadcore.Origin
	Work        work.Work
	Reconfigure bool
	FolderToken string
	FolderMode  string
	// PolicyChange requests only a new service-policy registration; Work carries its id, owner and fresh revision.
	PolicyChange *workstate.ServicePolicyChange
	// LocalCooperator selects an ordinary cooperator of a registered local Work.
	LocalCooperator *LocalCooperatorChange
}

// registerWithFolder is the fingerprint payload of a registration that names a work folder. The embedded input
// encodes flat, so the fields of the plain payload keep their names and order.
type registerWithFolder struct {
	work.RegisterWorkInput
	FolderToken string
	FolderMode  string
}

// outgoingRegister is the kind of the outbox request that registers a work with the executor. The domain
// kinds (execute and cancel) do not carry the configuration, so the runtime writes this kind beside them;
// Deliver loads the work and hands it to the Registrar.
const outgoingRegister work.OutgoingKind = "register"

// RegisterWork registers a work in the store. Registering the same configuration again is
// a replay or a no-op, and another configuration under the same id is a conflict (except a new revision of an
// assembly work, see RegisterWorkRequest.Reconfigure). A new or reconfigured
// registration also writes one register request into the outbox, before any attempt of the
// work can be written, so delivery registers the work first; a replay writes no request.
type RegisterWork struct {
	store workstate.Store
}

// NewRegisterWork wires the scenario to the store of the works.
func NewRegisterWork(store workstate.Store) *RegisterWork {
	return &RegisterWork{store: store}
}

// Execute registers req.Work under req.CommandID and returns the result of the command.
func (uc *RegisterWork) Execute(ctx context.Context, req RegisterWorkRequest) (CommandResult, error) {
	return uc.execute(ctx, req, nil)
}

// FolderStep is what a registration does to the folder of the work in the transaction of the command (see
// FolderStore.ApplyWithFolder): Mode read or write stores the folder that Check returns, none stores no folder, and
// the empty mode leaves it. Guard, when set, may refuse the command using transaction policy/revision history and
// whether a registration of the work is still queued for Core.
type FolderStep struct {
	Folders           FolderStore
	Mode              string
	Check             func(others []string) (string, error)
	ValidateSelection FolderSelectionCheck
	Guard             workstate.WorkRegistrationGuard
}

// ExecuteWithFolder is Execute with a folder step that commits with the registration: the receipt, the state and the
// folder are one change, and a replay of the command runs no step.
func (uc *RegisterWork) ExecuteWithFolder(ctx context.Context, req RegisterWorkRequest, step FolderStep) (CommandResult, error) {
	return uc.execute(ctx, req, &step)
}

func (uc *RegisterWork) execute(ctx context.Context, req RegisterWorkRequest, step *FolderStep) (CommandResult, error) {
	if req.PolicyChange != nil {
		if err := checkIDs(req.Work.ID, req.CommandID); err != nil {
			return CommandResult{}, err
		}
		return uc.registerPolicy(ctx, req)
	}
	if err := checkIDs(req.Work.ID, req.CommandID); err != nil {
		return CommandResult{}, err
	}
	if req.LocalCooperator != nil {
		return uc.registerLocalCooperator(ctx, req)
	}
	if err := refuseReserved(reservedIDsOf(req.Work)...); err != nil {
		return CommandResult{}, err
	}
	in := work.RegisterWorkInput{CommandRef: req.CommandID, Origin: req.Origin, Work: req.Work}
	payload := registrationPayload(in, req.FolderToken, req.FolderMode, req.Trial)
	p, err := bind("RegisterWork", payload, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		var (
			next work.State
			evs  []work.Event
			outs []work.Outgoing
			err  error
		)
		if req.Reconfigure && s.Work.ID != "" {
			w := req.Work
			// The confirmed cap may have changed after the assembly was fetched; inherit limits inside this transaction.
			w.Limits = serviceLimits(s, true, w.Limits)
			if s.Work.ConfigRevision != w.ConfigRevision {
				next, evs, outs, err = s.Reconfigure(work.ReconfigureInput{CommandRef: req.CommandID, Origin: req.Origin, Work: w})
			} else {
				current := in
				current.Work = w
				next, evs, outs, err = s.RegisterWork(current)
			}
			// What Core announced for the work belongs to the host and not to the assembly: a new revision keeps it.
			next.Work.Coop, next.Work.FilesOut, next.Work.Resources = s.Work.Coop, s.Work.FilesOut, s.Work.Resources
		} else {
			next, evs, outs, err = s.RegisterWork(in)
		}
		if err == nil && s.Work.ID == "" && req.Trial.Active() {
			if step == nil || !validTrial(req.Trial, req.Work.ID) || req.Trial.AcceptedTree != "" {
				return s, nil, nil, fmt.Errorf("%w: invalid team trial", work.ErrInvalid)
			}
			next.Trial = req.Trial
		}
		if err != nil || len(evs) == 0 || next.Work.LocalOnly {
			return next, evs, outs, err
		}
		return next, evs, append(outs, work.Outgoing{Kind: outgoingRegister, WorkID: req.Work.ID}), nil
	})
	if err != nil {
		return CommandResult{}, err
	}
	p = p.settle(settleEnv{ref: req.CommandID, origin: req.Origin})
	if step == nil {
		return commit(ctx, uc.store, req.Work.ID, req.CommandID, p)
	}
	apply := func(ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
		return step.Folders.ApplyWithFolder(ctx, workID, commandID, fingerprint, fn, step.Mode, step.Check, step.ValidateSelection, step.Guard)
	}
	return commitVia(ctx, apply, req.Work.ID, req.CommandID, p)
}

func registrationPayload(in work.RegisterWorkInput, folderToken, folderMode string, trial work.TeamTrial) any {
	if trial.Active() {
		return struct {
			registerWithFolder
			Trial work.TeamTrial
		}{registerWithFolder{RegisterWorkInput: in, FolderToken: folderToken, FolderMode: folderMode}, trial}
	}
	if folderToken != "" || (folderMode != "" && folderMode != workbridgev1.WorkspaceNone) {
		return registerWithFolder{RegisterWorkInput: in, FolderToken: folderToken, FolderMode: folderMode}
	}
	return in
}

// reservedIDsOf lists every id of a registration that must not be the reserved author of duty events: the owner, the
// representative and the participants.
func reservedIDsOf(w work.Work) []string {
	ids := []string{w.OwnerID, w.RepresentativeID}
	for _, p := range w.Participants {
		ids = append(ids, p.ID)
	}
	return ids
}
