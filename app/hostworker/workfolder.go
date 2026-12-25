package hostworker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// ErrWorkFolder reports a work folder the host will not run a turn in: it is not a real directory of the owner, or it
// overlaps the owner's home, a CLI or credential directory, the work core data or the host's own state (IMPL-067 B4 item
// 10, N5). The message names the rule, never the path.
var ErrWorkFolder = errors.New("work folder refused")

// WorkspaceRef is the answer of the local work core to the question which folder belongs to a work (the `workspace`
// operation of its socket, N6): the real path it checked and the mode registered for the work.
type WorkspaceRef struct {
	RealPath string
	Mode     string
	// Generation is the generation of the folder binding on this computer (IMPL-071 Z5): it grows with every write of the folder.
	Generation int64
	// Unprepared is why the dependencies of the project are not installed in the folder, one of the causes of package projectdeps.
	Unprepared string
}

// WorkspaceSource asks the work core of this computer for the folder of a work by the container id Core gave it. The folder
// path never leaves the computer. An error, or an answer with an empty path, means no folder: the turn is not started.
type WorkspaceSource interface {
	Workspace(ctx context.Context, containerID string) (WorkspaceRef, error)
}

// projectWorkspaceSource resolves the authorized box of an already-open native participant attempt.
type projectWorkspaceSource interface {
	ProjectWorkspace(ctx context.Context, containerID string, binding ports.WorkParticipantBinding, mode string) (WorkspaceRef, error)
}

// homeForbidden are the names under the owner's home that no work folder may equal, contain or lie in: the directories of
// the CLIs and of credentials, the work core data, the ssh keys and the library (item 10, N5).
func homeForbidden() []string {
	return []string{
		".ssh", ".gnupg", ".aws", ".kube", ".docker", ".claude", ".codex", ".config", ".local", ".cache", ".npm", ".nvm",
		".agent-threads", "workcore", "Library", ".Trash",
	}
}

// FolderRules are the host's rules for a work folder; the host builds them once from its own configuration.
type FolderRules struct {
	// Home is the owner's home directory.
	Home string
	// Forbidden are further absolute paths no folder may equal, contain or lie in: the work core data directory, the host's
	// state root, the homes of the CLIs and their login folders.
	Forbidden []string
	// UID is the user the folder must belong to.
	UID int
	// SystemRoots replace the default system directories (orch.SystemRoots) no folder may lie in; only tests set them.
	SystemRoots []string
}

// Check returns the real path of the work folder that the work core named. The path is resolved through links again here, so a
// folder swapped for a link since the core checked it is seen: the resolved path must be the one the core reported, the
// directory must belong to the owner, and it must not equal or contain the home, nor lie in a system root, a CLI or credential
// directory, or the host's own state. The CLI is given the returned path and nothing else.
func (r FolderRules) Check(reported string) (string, error) {
	if !filepath.IsAbs(reported) || filepath.Clean(reported) != reported {
		return "", fmt.Errorf("%w: not an absolute clean path", ErrWorkFolder)
	}
	resolved, err := filepath.EvalSymlinks(reported)
	if err != nil {
		return "", fmt.Errorf("%w: not resolvable", ErrWorkFolder)
	}
	if resolved != reported {
		return "", fmt.Errorf("%w: the path is, or passes through, a link", ErrWorkFolder)
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: not a directory", ErrWorkFolder)
	}
	if owner, ok := ownerOf(info); !ok || owner != r.UID {
		return "", fmt.Errorf("%w: not owned by the owner", ErrWorkFolder)
	}
	if resolved == string(filepath.Separator) || strings.Count(resolved, string(filepath.Separator)) < 2 {
		return "", fmt.Errorf("%w: too close to the root", ErrWorkFolder)
	}
	// The list of system directories is shared with the local work core's check (orch.SystemRoots).
	roots := r.SystemRoots
	if roots == nil {
		roots = orch.SystemRoots()
	}
	if orch.InSystemRoots(roots, resolved) {
		return "", fmt.Errorf("%w: inside a system directory", ErrWorkFolder)
	}
	if orch.InSystemTmp(resolved) {
		return "", fmt.Errorf("%w: inside the system temporary directory", ErrWorkFolder)
	}
	home := r.Home
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	if home == "" || !filepath.IsAbs(home) {
		return "", fmt.Errorf("%w: the owner's home is unknown", ErrWorkFolder)
	}
	if orch.Within(resolved, home) {
		return "", fmt.Errorf("%w: it is, or contains, the owner's home", ErrWorkFolder)
	}
	if orch.Within(home, resolved) {
		for _, name := range homeForbidden() {
			if orch.Within(filepath.Join(home, name), resolved) || orch.Within(resolved, filepath.Join(home, name)) {
				return "", fmt.Errorf("%w: overlaps a protected directory of the home", ErrWorkFolder)
			}
		}
	}
	for _, f := range r.Forbidden {
		if f == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(f); err == nil {
			f = resolved
		}
		if orch.Within(f, resolved) || orch.Within(resolved, f) {
			return "", fmt.Errorf("%w: overlaps a directory of the host", ErrWorkFolder)
		}
	}
	return resolved, nil
}

// folderPin remembers the identity of the checked folder so that a swap between the check and the start of the CLI is seen.
type folderPin struct {
	path string
	info os.FileInfo
	dir  *os.File
}

// pinFolder opens the checked folder and keeps it open until [folderPin.Close].
func pinFolder(path string) (*folderPin, error) {
	dir, err := os.Open(path) //nolint:gosec // the checked folder of the owner
	if err != nil {
		return nil, fmt.Errorf("%w: not openable", ErrWorkFolder)
	}
	info, err := dir.Stat()
	if err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("%w: not readable", ErrWorkFolder)
	}
	return &folderPin{path: path, info: info, dir: dir}, nil
}

// Verify reports an error when the path no longer names the pinned directory: it was replaced, moved or turned into a link.
func (p *folderPin) Verify() error {
	resolved, err := filepath.EvalSymlinks(p.path)
	if err != nil || resolved != p.path {
		return fmt.Errorf("%w: the path changed", ErrWorkFolder)
	}
	now, err := os.Stat(p.path)
	if err != nil || !os.SameFile(p.info, now) {
		return fmt.Errorf("%w: the directory was replaced", ErrWorkFolder)
	}
	return nil
}

// Close releases the pinned directory.
func (p *folderPin) Close() { _ = p.dir.Close() }

// WorkHost is the configuration of the Work folder and MCP support of a personal machine (IMPL-067 B4). A nil WorkHost
// announces nothing and runs no Work grant.
type WorkHost struct {
	// OwnerID is the owner of this computer; a Work run is accepted only from the owner. Empty accepts the run whose
	// requester is its budget owner, which Core and the Orchestrator already bound to the machine's owner.
	OwnerID string
	// Source answers which folder belongs to a work.
	Source WorkspaceSource
	// Rules check the folder at every turn.
	Rules FolderRules
	// ReadRoots are the toolchain directories the tools may read besides the system minimum.
	ReadRoots []string
	// DenyPaths are the CLI and credential directories (and the work core data) the tools can never read or write.
	DenyPaths []string
	// ProbeRoot is the directory under which each probe makes its fresh scratch directory.
	ProbeRoot string
	// MCP are the servers of the host's own definition file; their tools are listed at start and announced.
	MCP []orch.WorkMCP
	// ListTools lists the real tools of one MCP server; nil announces none. It runs at start, outside any sandbox.
	ListTools func(ctx context.Context, server orch.WorkMCP) ([]string, error)
	// Shell is the backend of the probe of the terminal of a work (IMPL-071 Z5); nil earns no work_shell_v1.
	Shell *ShellProbeBackend
}

// WorkspaceExecutor is a CLI adapter that can run a Work turn under the folder profile and probe the profile in its real
// sandbox. An adapter without it runs no Work grant.
type WorkspaceExecutor interface {
	RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error)
	ProbeWorkspace(ctx context.Context, root, mode string, readRoots []string) (orch.CanaryReport, error)
}

// workModes are the folder modes in the order they are probed.
func workModes() []string { return []string{workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite} }

// sortedUnique returns the sorted distinct values.
func sortedUnique(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}
