package hostworker

import (
	"context"
	"errors"
)

// ProductionStateRoot is the HOST_STATE_ROOT of a production worker. The launcher keeps its sessions under
// "sessions" beneath it, so this root fixes both directories that worker transfers rely on.
const ProductionStateRoot = "/var/lib/threads-host"

// ErrLauncherNotRun reports that the launcher was cut off or could not run a session transfer verb. Whether the verb
// took effect is then unknown; the launcher's verbs are idempotent, so a retry is safe.
var ErrLauncherNotRun = errors.New("session transfer verb not run")

// ErrLauncherRefused reports that the launcher refused a session transfer verb and changed nothing, for example
// because the destination holds content that is not this transfer's.
var ErrLauncherRefused = errors.New("session transfer verb refused")

// ErrLauncherBusy reports that the launcher refused a session transfer verb because the item or its session root is held
// by a unit, a launch or an earlier transfer. The verb changed nothing, but that holder may still finish, so an import's
// outcome stays unknown and a removal waits.
var ErrLauncherBusy = errors.New("session transfer verb busy")

// LauncherExport is the launcher's answer to an export: the size and the digest of the archive it wrote.
type LauncherExport struct {
	Archive int64
	SHA256  string
}

// LauncherImport is the launcher's answer to an import: the digest it read from the archive. Both a fresh import and
// a repeat of the same archive count as success.
type LauncherImport struct {
	SHA256 string
}

// LauncherRemove is the launcher's answer to a remove. Absent reports that nothing was there, which is a success too.
type LauncherRemove struct {
	Absent bool
}

// TransferLauncher runs the session transfer verbs of the launcher for one item (kind is "binding" or "work_session").
// An implementation returns [ErrLauncherRefused], [ErrLauncherBusy] or [ErrLauncherNotRun] for the matching cases and
// never includes the launcher's own words in an error.
type TransferLauncher interface {
	// Export writes the session item into outFile, denying the providers in deny, within maxBytes of content.
	Export(ctx context.Context, kind, ref, outFile string, deny []string, maxBytes int64) (LauncherExport, error)
	// Import unpacks the archive inFile into the session item, within maxBytes of content.
	Import(ctx context.Context, kind, ref, inFile string, maxBytes int64) (LauncherImport, error)
	// Remove moves the session item into the launcher's quarantine.
	Remove(ctx context.Context, kind, ref string) (LauncherRemove, error)
}

// ArchiveReceipt is what the Orchestrator holds of an uploaded archive.
type ArchiveReceipt struct {
	Size   int64
	SHA256 string
}

// ArchiveStore moves the archive of one item between this host and the Orchestrator. Both calls verify the size and the
// digest of the archive and fail when they do not match.
type ArchiveStore interface {
	// UploadArchive streams the archive file to the Orchestrator and returns the receipt it holds.
	UploadArchive(ctx context.Context, transferID, itemID, commandID string, fence int64, file string) (ArchiveReceipt, error)
	// DownloadArchive fetches the archive of the item into dest, which appears only once the bytes are verified.
	DownloadArchive(ctx context.Context, transferID, itemID, commandID string, fence int64, digest string, size int64, dest string) error
}

// TransferEntry is the journaled state of one transfer action on one item. Its fields must match the entry of the
// transfer journal, which the command wiring converts without copying.
type TransferEntry struct {
	State  string
	Fence  int64
	SHA256 string
	Size   int64
}

// TransferLedger is the durable record of transfer actions on this host, which survives restarts. Lock serializes the
// operations on one session item across command ids; the returned function releases it.
type TransferLedger interface {
	// Get returns the entry of action on the item of transfer, and false when none was written.
	Get(ctx context.Context, transfer, item, action string) (TransferEntry, bool, error)
	// Put replaces the entry of action on the item of transfer, durably.
	Put(ctx context.Context, transfer, item, action string, e TransferEntry) error
	// Lock holds the session item of kind and ref until the returned function is called.
	Lock(ctx context.Context, kind, ref string) (func(), error)
}

// TransferContract reports whether the launcher has the session transfer verbs. A false answer and an error both keep
// the host out of worker transfers.
type TransferContract interface {
	// SessionTransferContract reports whether the launcher answers the session transfer contract probe.
	SessionTransferContract(ctx context.Context) (bool, error)
}

// TransferReadiness reports whether this host takes part in worker transfers, and so announces worker_transfer_v1.
type TransferReadiness interface {
	// Ready reports whether the production layout and the launcher's session transfer verbs are both present.
	Ready(ctx context.Context) bool
}
