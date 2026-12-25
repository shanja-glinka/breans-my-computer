package workruntime

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// ErrFolderWorkRegistered reports a folder set for a work that is registered already. The folder of a registered work
// changes with its registration (register --assembly --workspace), which checks it against the registration queue.
var ErrFolderWorkRegistered = errors.New("workruntime: the work is registered; its folder changes with a registration")

// FolderRequest names the folder the owner chooses for a work on this computer before the work exists (IMPL-067 B5,
// R3-5b). Mode is read or write; the folder of a work that uses none is not chosen.
type FolderRequest struct {
	WorkID string
	Path   string
	Mode   string
}

// FolderView is the folder stored for a work: its real path and its mode. Found is false when none is stored. The path
// is shown to the owner on this computer only and never reaches Core.
type FolderView struct {
	Path  string
	Mode  string
	Found bool
}

// SetWorkFolder stores the folder the owner chose for a work id that is not registered yet, so a creation from an
// assembly revision whose role needs a folder finds it (a creation without one fails with workspace_required). The
// folder goes through the same check as a folder of a registration (CheckFolder: absolute, a directory of the owner, not
// the home directory, not a protected or system directory, not overlapping the folder of another work), and the stored
// path is the real path the check returned. It refuses a registered work, whose folder changes with its registration:
// the registration test and the write are one statement of the store, so a registration that lands between the check of
// the folder and its write is not overwritten.
type SetWorkFolder struct {
	folders FolderChooser
	states  workstate.Store
	policy  FolderPolicy
}

// FolderChooser stores a chosen folder and lists the folders of the other works; the SQLite store implements it.
type FolderChooser interface {
	// OtherFolders returns the folder paths of the registered works other than workID.
	OtherFolders(ctx context.Context, workID string) ([]string, error)
	// ChooseFolder stores the folder of a work that is not registered, atomically with that check: it changes nothing and
	// answers false when the work is registered, also when it registered since the caller looked.
	ChooseFolder(ctx context.Context, workID, path, mode string) (bool, error)
}

// NewSetWorkFolder wires the scenario to the folder store, the store of the works (for the early refusal of a registered
// work) and the policy of the check.
func NewSetWorkFolder(folders FolderChooser, states workstate.Store, policy FolderPolicy) *SetWorkFolder {
	return &SetWorkFolder{folders: folders, states: states, policy: policy}
}

// Execute checks and stores the folder. A folder that fails its check is a *FolderError and nothing is stored.
func (uc *SetWorkFolder) Execute(ctx context.Context, req FolderRequest) (FolderView, error) {
	realPath, err := uc.Check(ctx, req)
	if err != nil {
		return FolderView{}, err
	}
	stored, err := uc.folders.ChooseFolder(ctx, req.WorkID, realPath, req.Mode)
	if err != nil {
		return FolderView{}, err
	}
	if !stored {
		return FolderView{}, ErrFolderWorkRegistered
	}
	return FolderView{Path: realPath, Mode: req.Mode, Found: true}, nil
}

// Check runs every refusal of Execute that comes before the write and returns the real path of the folder: the work id and the mode,
// a work that is registered already, and the check of the folder against the folders of the other works and of its display name. It stores nothing; a box
// uses it to look at the folder the owner chose before it makes a worktree of it. The write still decides a registration that lands
// after this check.
func (uc *SetWorkFolder) Check(ctx context.Context, req FolderRequest) (string, error) {
	if req.WorkID == "" || len(req.WorkID) > workv1.MaxIDBytes {
		return "", fmt.Errorf("a folder needs a work id of 1 to %d bytes", workv1.MaxIDBytes)
	}
	if req.Mode != workbridgev1.WorkspaceRead && req.Mode != workbridgev1.WorkspaceWrite {
		return "", &FolderError{Reason: FolderMode}
	}
	// A registered work is refused before its folder is looked at, so the reason is work_registered whatever the path. The
	// early look is only a cheap refusal: ChooseFolder decides a registration that lands after it.
	if _, err := uc.states.Load(ctx, req.WorkID); err == nil {
		return "", ErrFolderWorkRegistered
	} else if !errors.Is(err, workstate.ErrUnknownWork) {
		return "", fmt.Errorf("load work %q: %w", req.WorkID, err)
	}
	others, err := uc.folders.OtherFolders(ctx, req.WorkID)
	if err != nil {
		return "", err
	}
	realPath, err := CheckFolder(req.Path, uc.policy, others)
	if err != nil {
		return "", err
	}
	// The name the product shows is checked before anything is bound or made: a folder whose name the contract refuses (a control
	// character) would be bound here and its answer refused, so the owner would see a failure for a choice that took effect.
	if !workbridgev1.ValidFolderDisplayName(filepath.Base(realPath)) {
		return "", &FolderError{Reason: FolderNameInvalid}
	}
	return realPath, nil
}

// ShowWorkFolder reads the folder stored for a work.
type ShowWorkFolder struct {
	folders FolderReader
}

// NewShowWorkFolder wires the scenario to the folder store.
func NewShowWorkFolder(folders FolderReader) *ShowWorkFolder {
	return &ShowWorkFolder{folders: folders}
}

// Execute returns the stored folder; a work with none, or with mode none, is not found.
func (uc *ShowWorkFolder) Execute(ctx context.Context, workID string) (FolderView, error) {
	path, mode, found, err := uc.folders.Folder(ctx, workID)
	if err != nil {
		return FolderView{}, err
	}
	if !found || path == "" {
		return FolderView{}, nil
	}
	return FolderView{Path: path, Mode: mode, Found: true}, nil
}
