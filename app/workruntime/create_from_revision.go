package workruntime

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// creationCommandPrefix starts the id of the local command that builds the work of a creation, so building the same
// work twice is a replay of one command.
const creationCommandPrefix = "creation:"

// CreationRefusal reports a creation this computer cannot build. Code is one of the workbridgev1.CreationFail* words
// (or a code of the computer check); the host reports it to Core and builds nothing.
type CreationRefusal struct {
	Code string
}

// Error describes the refusal by its code.
func (e *CreationRefusal) Error() string { return "work creation refused: " + e.Code }

// FolderReader reads the work folder the owner chose on this computer; FolderStore implements it.
type FolderReader interface {
	// Folder returns the stored path and mode of the work and whether a row exists.
	Folder(ctx context.Context, workID string) (path, mode string, found bool, err error)
}

// CreationPlan is a creation that passed its checks: Workspace is the folder the owner chose locally, empty when no
// role of the assembly uses one.
type CreationPlan struct {
	Trial                 work.TeamTrial
	WorkID                string
	OwnerID               string
	Revision              string
	Workspace             string
	WorkspaceMode         string
	RequiredWorkspaceMode string
	// NoService is true when the creation froze the switch "Cooperation" off (IMPL-067 10G-S, V3): the work is built with the
	// team alone, whatever service participants the assembly answer lists.
	NoService bool
}

// CreateFromRevision builds the local work of a creation from an assembly revision with the registration of an
// assembly (RegisterAssembly): the same operations as a work registered by the owner from the command line, so the
// participants, roles and review rounds come from the revision and there is no second way to build a work. It
// checks first and writes nothing when a check fails, so a refused creation leaves no half-built work.
type CreateFromRevision struct {
	assemblies AssemblySource
	register   *RegisterAssembly
	folders    FolderReader
	check      ports.CreationCheck
	// projects prepares the folder a creation asks for; nil refuses such a creation as workspace_required (WithProjectFolders).
	projects *ProjectFolders
}

// NewCreateFromRevision wires the scenario to the assembly source, the registration of an assembly, the folders the
// owner chose and the check of the computer.
func NewCreateFromRevision(assemblies AssemblySource, register *RegisterAssembly, folders FolderReader, check ports.CreationCheck) *CreateFromRevision {
	return &CreateFromRevision{assemblies: assemblies, register: register, folders: folders, check: check}
}

// Prepare fetches the revision and checks that this computer can build the work, with the capabilities Core says it announced (host): the revision is readable and
// well formed, the computer check passes, and a role that needs a folder has one chosen locally (R3-5b). A refusal is
// a *CreationRefusal; any other error is not final and the creation is asked again. A folder the creation asks the computer to prepare
// (D-224 item 3) is prepared once every other check passed, so a creation this computer cannot build leaves no folder behind.
func (uc *CreateFromRevision) Prepare(ctx context.Context, workID, ownerID, revision string, host ports.HostCapabilities, wish workbridgev1.ProjectFolder, wantStack bool) (CreationPlan, error) {
	asm, err := uc.assemblies.Assembly(ctx, workID, revision)
	if err != nil {
		if _, refused := errors.AsType[*workstate.RefusedError](err); refused {
			return CreationPlan{}, &CreationRefusal{Code: workbridgev1.CreationFailAssembly}
		}
		return CreationPlan{}, fmt.Errorf("fetch assembly revision: %w", err)
	}
	if asm.Revision != revision {
		return CreationPlan{}, &CreationRefusal{Code: workbridgev1.CreationFailAssembly}
	}
	_, mode, err := workOfAssembly(asm, RegisterAssemblyRequest{WorkID: workID, OwnerID: ownerID, Revision: revision})
	if err != nil {
		return CreationPlan{}, &CreationRefusal{Code: workbridgev1.CreationFailAssembly}
	}
	if code, err := uc.checkComputer(ctx, asm, host); err != nil || code != "" {
		return CreationPlan{}, orRefusal(code, err)
	}
	if trialOf(wish).Active() && (wish.TrialOf == "" || !wish.Valid() || wish.TrialOf == workID || mode == workbridgev1.WorkspaceNone || uc.projects == nil) {
		return CreationPlan{}, &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
	}
	if mode == workbridgev1.WorkspaceNone {
		return CreationPlan{WorkID: workID, OwnerID: ownerID, Revision: revision, RequiredWorkspaceMode: mode}, nil
	}
	if wish.Set() && uc.projects != nil {
		if err := uc.projects.Prepare(ctx, workID, mode, wish, wantStack); err != nil {
			return CreationPlan{}, err
		}
	}
	path, selectedMode, found, err := uc.folders.Folder(ctx, workID)
	if err != nil {
		return CreationPlan{}, fmt.Errorf("read the folder of work %q: %w", workID, err)
	}
	if !found || path == "" || !folderModeSufficient(selectedMode, mode) {
		return CreationPlan{}, &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
	}
	return CreationPlan{
		WorkID: workID, OwnerID: ownerID, Revision: revision, Workspace: path,
		WorkspaceMode: selectedMode, RequiredWorkspaceMode: mode, Trial: trialOf(wish),
	}, nil
}

// checkComputer asks the check of the computer; no check passes every assembly.
func (uc *CreateFromRevision) checkComputer(ctx context.Context, asm workbridgev1.AssemblyResponse, host ports.HostCapabilities) (string, error) {
	if uc.check == nil {
		return "", nil
	}
	return uc.check.CheckCreation(ctx, asm, host)
}

// orRefusal returns the failure of a check as it is, or the refusal of its code.
func orRefusal(code string, err error) error {
	if err != nil {
		return fmt.Errorf("check the computer for the assembly: %w", err)
	}
	return &CreationRefusal{Code: code}
}

// Build writes the local work of the plan in one transaction with its folder, and queues its registration for
// Core. Building the same plan again is a replay and writes nothing. A folder the policy refuses and an assembly the
// work refuses are a *CreationRefusal, and nothing was written; any other error is not final.
func (uc *CreateFromRevision) Build(ctx context.Context, plan CreationPlan) error {
	if plan.Trial.Active() {
		if _, _, ok := boxSource(plan.Workspace, plan.WorkID); !ok || !validTrial(plan.Trial, plan.WorkID) || plan.Trial.AcceptedTree != "" {
			return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
		}
	}
	if plan.RequiredWorkspaceMode == workbridgev1.WorkspaceNone {
		if plan.Workspace != "" || plan.WorkspaceMode != "" {
			return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
		}
	} else {
		st, loadErr := uc.register.store.Load(ctx, plan.WorkID)
		registeredReplay := loadErr == nil && st.Work.ConfigRevision == plan.Revision
		if registeredReplay && !sameTrial(st.Trial, plan.Trial) {
			return &CreationRefusal{Code: workbridgev1.CreationFailAssembly}
		}
		if loadErr != nil && !errors.Is(loadErr, workstate.ErrUnknownWork) {
			return fmt.Errorf("recheck work %q before registration: %w", plan.WorkID, loadErr)
		}
		path, mode, found, err := uc.folders.Folder(ctx, plan.WorkID)
		if err != nil {
			return fmt.Errorf("recheck the folder of work %q: %w", plan.WorkID, err)
		}
		if registeredReplay {
			// Registration narrows a writable selection to the role's read mode. A replay verifies that committed result.
			if !found || path == "" || path != plan.Workspace || mode != plan.RequiredWorkspaceMode {
				return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
			}
		} else if !found || path == "" || path != plan.Workspace || mode != plan.WorkspaceMode || !folderModeSufficient(mode, plan.RequiredWorkspaceMode) {
			return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
		}
	}
	_, err := uc.register.Execute(ctx, RegisterAssemblyRequest{
		WorkID: plan.WorkID, CommandID: creationCommandPrefix + plan.WorkID, OwnerID: plan.OwnerID,
		Revision: plan.Revision, Workspace: plan.Workspace, ChosenWorkspaceMode: plan.WorkspaceMode, NoService: plan.NoService, Trial: plan.Trial,
	})
	if err == nil {
		return nil
	}
	if _, folder := errors.AsType[*FolderError](err); folder {
		return &CreationRefusal{Code: workbridgev1.CreationFailWorkspaceRequired}
	}
	if errors.Is(err, work.ErrInvalid) || errors.Is(err, work.ErrConflict) || errors.Is(err, workstate.ErrFingerprintMismatch) {
		return &CreationRefusal{Code: workbridgev1.CreationFailAssembly}
	}
	return fmt.Errorf("build work %q from revision %q: %w", plan.WorkID, plan.Revision, err)
}

// folderModeSufficient reports whether the owner's chosen folder mode covers every access the assembly role requires.
func folderModeSufficient(chosen, required string) bool {
	switch required {
	case workbridgev1.WorkspaceRead:
		return chosen == workbridgev1.WorkspaceRead || chosen == workbridgev1.WorkspaceWrite
	case workbridgev1.WorkspaceWrite:
		return chosen == workbridgev1.WorkspaceWrite
	default:
		return false
	}
}
