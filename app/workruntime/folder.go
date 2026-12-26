package workruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// maxFolderPathBytes bounds a work folder path.
const maxFolderPathBytes = 4096

// Reasons a work folder is refused (IMPL-067 B4 item 10, N5). A reason is a fixed word: it never carries the path, so
// no error, receipt or log line of the work core names the folder.
const (
	FolderNotAbsolute = "not_absolute"
	FolderNotFound    = "not_found"
	FolderNotDir      = "not_a_directory"
	FolderNotOwned    = "not_owned"
	FolderHome        = "home_or_parent"
	FolderSystem      = "system_directory"
	FolderProtected   = "protected"
	FolderOverlap     = "overlaps_other_work"
	FolderMode        = "unknown_mode"
	FolderNoHome      = "home_unknown"
	FolderChanged     = "changed_during_check"
	// FolderNameInvalid: the name of the folder holds a control character or is longer than the display name Core keeps; the
	// choice of a folder is refused by it before anything is bound (workbridgev1.ValidFolderDisplayName).
	FolderNameInvalid = workbridgev1.FolderReasonNameInvalid
)

// FolderError reports a work folder that fails its check. Reason is one of the Folder* words.
type FolderError struct {
	Reason string
}

// Error describes the refusal by its reason only.
func (e *FolderError) Error() string { return "work folder refused: " + e.Reason }

// FolderPolicy is what the check of a work folder compares the folder with. Home is the home directory of the user.
// Protected lists the directories no work folder may equal, contain or lie in: the directories of the CLIs and of the
// credentials, the data directory of the work core, ~/.ssh and ~/Library. UID is the user that must own the folder.
//
// HomeUnknown says the home directory of the user could not be found. Every rule above that names the home directory
// would then be missing, so no folder is accepted at all (FolderNoHome): the folder modes read and write stay off
// until the home directory is known, and a work without a folder is not affected.
type FolderPolicy struct {
	Home        string
	Protected   []string
	UID         int
	HomeUnknown bool
	// SystemRoots are the system directories no folder may lie in. The work core command fills it with
	// orchestration.SystemDirectories, the list the host checks too (this package may not import the domain of the
	// orchestrator); tests leave it empty to place a folder under the temporary directory of the machine.
	SystemRoots []string
}

// CheckFolder resolves path and returns its realPath path when it may be the folder of a work (N5): it is absolute, exists
// and is a directory (every symbolic link resolved), is owned by the user, is not in a system directory (the list the host
// also uses), is not the home directory and does not
// contain it, does not equal, contain or lie in a protected directory, and does not overlap the folder of another
// work. Inside the home directory any other directory is allowed. Directories are compared by identity (os.SameFile)
// where they exist, so a different spelling of a name on a case-insensitive disk or a hard link to a directory does not
// get around the rules. The check runs at registration and at every start of a run, because the disk can change
// between them; the caller uses the returned path, never the one it passed.
func CheckFolder(path string, pol FolderPolicy, others []string) (string, error) {
	return checkFolder(path, pol, others, false)
}

// CheckDeskFolder also accepts folders inside the owner's cloud drive.
func CheckDeskFolder(path string, pol FolderPolicy) (string, error) {
	return checkFolder(path, pol, nil, true)
}

func checkFolder(path string, pol FolderPolicy, others []string, desk bool) (string, error) {
	refuse := func(reason string) (string, error) { return "", &FolderError{Reason: reason} }
	if path == "" || len(path) > maxFolderPathBytes || !utf8.ValidString(path) || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return refuse(FolderNotAbsolute)
	}
	if pol.HomeUnknown {
		return refuse(FolderNoHome)
	}
	realPath, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return refuse(FolderNotFound)
	}
	info, err := os.Stat(realPath)
	if err != nil {
		return refuse(FolderNotFound)
	}
	if !info.IsDir() {
		return refuse(FolderNotDir)
	}
	for _, root := range pol.SystemRoots {
		if rel := overlapping(realPath, resolved(root)); rel == overlapEqual || rel == overlapInside {
			return refuse(FolderSystem)
		}
	}
	if pol.Home != "" {
		if rel := overlapping(realPath, resolved(pol.Home)); rel == overlapEqual || rel == overlapContains {
			return refuse(FolderHome)
		}
	}
	library := filepath.Join(pol.Home, "Library")
	cloud := desk && pol.Home != "" && insideCloudDrive(library, realPath)
	for _, p := range pol.Protected {
		if cloud && filepath.Clean(p) == library {
			cloud = false
			continue
		}
		if overlapping(realPath, resolved(p)) != overlapNone {
			return refuse(FolderProtected)
		}
	}
	for _, o := range others {
		if overlapping(realPath, resolved(o)) != overlapNone {
			return refuse(FolderOverlap)
		}
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != pol.UID {
		return refuse(FolderNotOwned)
	}
	return realPath, nil
}

func insideCloudDrive(library, path string) bool {
	rel, err := filepath.Rel(library, path)
	if err != nil {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) < 3 {
		return false
	}
	switch parts[0] {
	case "Mobile Documents":
		return parts[1] == "com~apple~CloudDocs"
	case "CloudStorage":
		return parts[1] != ""
	}
	return false
}

// overlap tells how two directories relate.
type overlap int

const (
	overlapNone     overlap = iota
	overlapEqual            // the same directory
	overlapInside           // a lies in b
	overlapContains         // a contains b
)

// overlapping reports how directory a relates to directory b. Where both exist they are compared by identity along the
// chain of their parents; a directory that does not exist is compared by its cleaned path.
func overlapping(a, b string) overlap {
	ai, aerr := os.Stat(a)
	bi, berr := os.Stat(b)
	if aerr != nil || berr != nil {
		return lexical(a, b)
	}
	if os.SameFile(ai, bi) {
		return overlapEqual
	}
	if onChain(a, bi) {
		return overlapInside
	}
	if onChain(b, ai) {
		return overlapContains
	}
	return overlapNone
}

// onChain reports whether target is one of the parents of path (not path itself), comparing by identity.
func onChain(path string, target os.FileInfo) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, target) {
			return true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return false
		}
	}
}

// lexical relates two cleaned paths by their text, for a directory that does not exist.
func lexical(a, b string) overlap {
	a, b = filepath.Clean(a), filepath.Clean(b)
	switch {
	case a == b:
		return overlapEqual
	case strings.HasPrefix(a, b+string(filepath.Separator)):
		return overlapInside
	case strings.HasPrefix(b, a+string(filepath.Separator)):
		return overlapContains
	}
	return overlapNone
}

// resolved returns p with its symbolic links resolved, or the cleaned p when it cannot be resolved.
func resolved(p string) string {
	if realPath, err := filepath.EvalSymlinks(p); err == nil {
		return realPath
	}
	return filepath.Clean(p)
}

// FolderStore is the local store of the work folders. The path of a folder is in it and nowhere else.
type FolderStore interface {
	// SetFolder stores the folder of a work; mode none keeps no path.
	SetFolder(ctx context.Context, workID, path, mode string) error
	// Folder returns the stored path and mode of the work and whether a row exists.
	Folder(ctx context.Context, workID string) (path, mode string, found bool, err error)
	// WorkByContainer returns the work Core gave the container id.
	WorkByContainer(ctx context.Context, containerID string) (string, bool, error)
	// OtherFolders returns the folder paths of the registered works other than workID.
	OtherFolders(ctx context.Context, workID string) ([]string, error)
	// ApplyWithFolder applies a transition like workstate.Store.Apply and, in the same transaction, runs a folder
	// step once the transition succeeded: guard (when not nil) receives the transaction's policy/revision history and
	// whether a registration of the work is still undelivered; validateSelection (when not nil) checks the path and mode the owner selected before
	// creation; mode read or write stores the path that check returns for the folders of the other registered works;
	// none stores no folder; the empty mode leaves it. A stored receipt with the same fingerprint is returned as it is
	// and the step does not run, so a replay never moves a folder, and a failing step leaves no receipt, no state and
	// no folder.
	ApplyWithFolder(
		ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition,
		mode string, check func(others []string) (string, error), validateSelection func(path, mode string, found bool) error, guard workstate.WorkRegistrationGuard,
	) (workstate.Receipt, work.State, error)
	// FolderToken names a resolved folder path by a keyed hash for the fingerprint of a registration; it reveals
	// no path.
	FolderToken(ctx context.Context, realPath string) (string, error)
}

// FolderSelectionCheck validates the stored pre-creation folder path and mode inside the work registration transaction.
type FolderSelectionCheck func(path, mode string, found bool) error

// ErrNoFolder reports a folder request for a work or a container this work core does not know.
var ErrNoFolder = errors.New("workruntime: no such work")

// WorkspaceRequest asks which folder belongs to a work. ContainerID is the id Core gave the work; the work core learns
// it from the answer of the registration.
type WorkspaceRequest struct {
	ContainerID string
	// Project binds a project workspace request to its already open native participant attempt.
	Project *workskillv1.Binding
	// Mode is the actual mode granted to the attempt by the host. A workspace request cannot widen it.
	Mode string
}

// WorkspaceResult is the folder of a work, freshly checked: its realPath path and its mode. Mode none has an empty path.
type WorkspaceResult struct {
	RealPath string
	Mode     string
	// Generation is the generation of the folder binding (IMPL-071 Z5): it grows with every write of the folder, so a reader that
	// saw the same value before and after an action knows the folder was not rebound meanwhile. Zero when the store keeps none.
	Generation int64
	// Unprepared says why the dependencies of the project are not installed in the folder, one of the causes of package projectdeps; ""
	// when they are, or when there is nothing to install (D-223 item 1).
	Unprepared string
}

// folderGenerations is the optional part of a folder store that keeps the generation of the folder binding.
type folderGenerations interface {
	FolderGeneration(ctx context.Context, workID string) (int64, error)
}

// Workspace answers the host worker which folder a run of a work uses (N6). It checks the folder again on every
// call, so the path it returns is the realPath path as the disk has it now.
type Workspace struct {
	folders   FolderStore
	policy    FolderPolicy
	gate      FolderGate
	resources *BoxResources
	projects  workstate.ProjectBoxDisk
	attempts  projectAttemptStore
}

// FolderGate is the gate of the folder of a work (IMPL-071, D-143): it refuses a folder the resource of the work does not admit now. The
// scenario of the resources implements it.
type FolderGate interface {
	CheckFolder(ctx context.Context, workID string) error
}

// WithGate sets the gate every grant of the folder passes: a move, a prepared request, an attachment and a shell all ask the folder here.
// It returns the receiver.
func (uc *Workspace) WithGate(g FolderGate) *Workspace {
	uc.gate = g
	return uc
}

// NewWorkspace wires the scenario to the folder store and the policy of the check.
func NewWorkspace(folders FolderStore, policy FolderPolicy) *Workspace {
	return &Workspace{folders: folders, policy: policy}
}

// Execute resolves the work by its container id (an unknown container is ErrNoFolder), re-checks its folder and returns the realPath path with the mode. A work without a folder
// answers mode none. A folder that no longer passes the check is a *FolderError and no path.
func (uc *Workspace) Execute(ctx context.Context, req WorkspaceRequest) (WorkspaceResult, error) {
	if req.ContainerID == "" {
		return WorkspaceResult{}, ErrNoFolder
	}
	workID, found, err := uc.folders.WorkByContainer(ctx, req.ContainerID)
	if err != nil {
		return WorkspaceResult{}, err
	}
	if !found {
		return WorkspaceResult{}, ErrNoFolder
	}
	if req.Project != nil {
		if req.Project.Ref.WorkID != workID {
			return WorkspaceResult{}, projectFolderError("project_attempt_unavailable")
		}
		res, err := uc.projectFolder(ctx, *req.Project, req.Mode, true)
		if err != nil {
			return res, err
		}
		res.Unprepared = uc.resources.prepareAttempt(ctx, workID, req.Project.Ref.ExecutionRequestID, res.RealPath)
		return res, nil
	}
	if uc.gate != nil {
		if err := uc.gate.CheckFolder(ctx, workID); err != nil {
			return WorkspaceResult{}, err
		}
	}
	generation := int64(0)
	if g, ok := uc.folders.(folderGenerations); ok {
		if generation, err = g.FolderGeneration(ctx, workID); err != nil {
			return WorkspaceResult{}, err
		}
	}
	path, mode, found, err := uc.folders.Folder(ctx, workID)
	if err != nil {
		return WorkspaceResult{}, err
	}
	if !found || mode == workbridgev1.WorkspaceNone {
		return WorkspaceResult{Mode: workbridgev1.WorkspaceNone, Generation: generation}, nil
	}
	res, err := uc.check(ctx, workID, path, mode)
	res.Generation = generation
	if err == nil && uc.resources != nil {
		res.Unprepared = uc.resources.unpreparedCause(workID)
	}
	return res, err
}

// check re-checks the stored folder of a work against the other folders and the policy.
func (uc *Workspace) check(ctx context.Context, workID, path, mode string) (WorkspaceResult, error) {
	others, err := uc.folders.OtherFolders(ctx, workID)
	if err != nil {
		return WorkspaceResult{}, err
	}
	realPath, err := CheckFolder(path, uc.policy, others)
	if err != nil {
		return WorkspaceResult{}, err
	}
	return WorkspaceResult{RealPath: realPath, Mode: mode}, nil
}

// checkMode refuses a mode other than none, read or write.
func checkMode(mode string) error {
	switch mode {
	case workbridgev1.WorkspaceNone, workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite:
		return nil
	}
	return &FolderError{Reason: FolderMode}
}
