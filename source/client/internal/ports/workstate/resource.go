package workstate

import "context"

// States of a reserve of the terminal of a work (IMPL-071, D-143): the folder is taken for a shell before it is started.
const (
	// ShellReserved is a shell whose start was allowed and not confirmed.
	ShellReserved = "reserved"
	// ShellLive is a shell that was started.
	ShellLive = "live"
	// ShellClosed is a settled reserve: the shell ended.
	ShellClosed = "closed"
	// ShellCancelled is a settled reserve: the start did not take place.
	ShellCancelled = "cancelled"
	// ShellRevoking is a reserve the core withdrew; the host answers by cancelling the start or by stopping the shell.
	ShellRevoking = "revoking"
	// ShellUnknown is a reserve whose outcome the host lost, for example with a restart.
	ShellUnknown = "unknown"
)

// ShellReserve is the reserve of one terminal start of a work.
type ShellReserve struct {
	ID, Session, Tmux string
	Generation        int64
	State             string
	AtMs              int64
}

// Settled reports whether the reserve is over and no longer holds the folder.
func (r ShellReserve) Settled() bool { return r.State == ShellClosed || r.State == ShellCancelled }

// PeerFolder is the folder of another work of the owner on this computer, as the neighbour check needs it: where it is bound, whether the
// work has a task not done, stopped or failed, and the identity of the common git directory when its record names one.
type PeerFolder struct {
	WorkID, Path     string
	Active           bool
	HasIdentity      bool
	RepoDev, RepoIno uint64
}

// ResourceBook is what the scenario of the resources of a work needs of the store besides [Store]: the folder, the neighbours, the works that
// have a resource and the reserves of the terminal. The local work store implements it.
type ResourceBook interface {
	Store
	Catalog
	// Folder returns the path and the mode of the folder of the work.
	Folder(ctx context.Context, workID string) (path, mode string, found bool, err error)
	// PeerFolders returns the folders of the other works that are bound to one.
	PeerFolders(ctx context.Context, workID string) ([]PeerFolder, error)
	// ResourceWorks returns the ids of the works that have a resource record.
	ResourceWorks(ctx context.Context) ([]string, error)
	// ShellReserves returns the reserves of the work, oldest first.
	ShellReserves(ctx context.Context, workID string) ([]ShellReserve, error)
	// PutShellReserve writes a reserve, a new one or the new state of an existing one.
	PutShellReserve(ctx context.Context, workID string, r ShellReserve) error
	// DeleteShellReserve removes a settled reserve.
	DeleteShellReserve(ctx context.Context, workID, id string) error
	// BumpFolderGeneration raises the generation of the folder binding without changing the folder: a box opened or taken away.
	BumpFolderGeneration(ctx context.Context, workID string) error
}
