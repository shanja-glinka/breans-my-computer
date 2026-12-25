package main

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/transferjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// transferIdle is how long an archive stream may stay without any byte moving before it is cut off.
const transferIdle = 2 * time.Minute

// newTransferWorker composes the worker transfer handler of a main or shared host (IMPL-059 B5b-2). A personal
// computer has none, and neither does a host without the launcher or whose signer carries no transfer proof. The
// journal lives under the state root, and the archives go to the configured Orchestrator only.
func newTransferWorker(cfg config.HostWorkerConfig, state string, signer machinehttp.Signer, launcher *agentlauncher.Launcher) (*hostworker.TransferWorker, error) {
	if cfg.PersonalKeyRoot != "" || cfg.Fake || launcher == nil {
		return nil, nil
	}
	proof, ok := signer.(hostclient.TransferSigner)
	if !ok {
		return nil, nil
	}
	journal, err := transferjournal.Open(filepath.Join(state, "transfer", "journal"))
	if err != nil {
		return nil, err
	}
	stream, err := machinehttp.NewStreamClient(transferIdle)
	if err != nil {
		return nil, err
	}
	archives, err := hostclient.NewArchives(cfg.OrchURL, stream, proof)
	if err != nil {
		return nil, err
	}
	return hostworker.NewTransferWorker(hostworker.TransferConfig{
		StateRoot: state,
		Layout:    hostworker.ProductionLayout(state),
		Launcher:  transferLauncher{launcher: launcher},
		Archives:  archiveStore{archives: archives},
		Ledger:    transferLedger{journal: journal},
		Contract:  launcher,
	})
}

// transferLauncher adapts the launcher's session transfer verbs to the handler. The launcher's errors keep only their
// kind: the handler's reasons are fixed codes, so no launcher words reach a report or a log.
type transferLauncher struct {
	launcher *agentlauncher.Launcher
}

// Export runs the launcher's session export of one item.
func (l transferLauncher) Export(ctx context.Context, kind, ref, outFile string, deny []string, maxBytes int64) (hostworker.LauncherExport, error) {
	res, err := l.launcher.Export(ctx, kind, ref, outFile, deny, maxBytes)
	if err != nil {
		return hostworker.LauncherExport{}, launcherError(err)
	}
	return hostworker.LauncherExport{Archive: res.Archive, SHA256: res.SHA256}, nil
}

// Import runs the launcher's session import of one item.
func (l transferLauncher) Import(ctx context.Context, kind, ref, inFile string, maxBytes int64) (hostworker.LauncherImport, error) {
	res, err := l.launcher.Import(ctx, kind, ref, inFile, maxBytes)
	if err != nil {
		return hostworker.LauncherImport{}, launcherError(err)
	}
	return hostworker.LauncherImport{SHA256: res.SHA256}, nil
}

// Remove runs the launcher's session remove of one item.
func (l transferLauncher) Remove(ctx context.Context, kind, ref string) (hostworker.LauncherRemove, error) {
	res, err := l.launcher.Remove(ctx, kind, ref)
	if err != nil {
		return hostworker.LauncherRemove{}, launcherError(err)
	}
	return hostworker.LauncherRemove{Absent: res.Absent}, nil
}

// launcherError maps a launcher error to the handler's error kinds; anything else is a plain failure.
func launcherError(err error) error {
	switch {
	case errors.Is(err, agentlauncher.ErrTransferNotRun):
		return hostworker.ErrLauncherNotRun
	case errors.Is(err, agentlauncher.ErrTransferBusy):
		return hostworker.ErrLauncherBusy
	case errors.Is(err, agentlauncher.ErrTransferRefused):
		return hostworker.ErrLauncherRefused
	default:
		return errors.New("session transfer verb failed")
	}
}

// archiveStore adapts the archive client to the handler's receipt type.
type archiveStore struct {
	archives *hostclient.Archives
}

// UploadArchive streams the archive of one item to the Orchestrator.
func (s archiveStore) UploadArchive(ctx context.Context, transferID, itemID, commandID string, fence int64, file string) (hostworker.ArchiveReceipt, error) {
	rec, err := s.archives.UploadArchive(ctx, transferID, itemID, commandID, fence, file)
	if err != nil {
		return hostworker.ArchiveReceipt{}, err
	}
	return hostworker.ArchiveReceipt{Size: rec.Size, SHA256: rec.SHA256}, nil
}

// DownloadArchive fetches the archive of one item into dest.
func (s archiveStore) DownloadArchive(ctx context.Context, transferID, itemID, commandID string, fence int64, digest string, size int64, dest string) error {
	return s.archives.DownloadArchive(ctx, transferID, itemID, commandID, fence, digest, size, dest)
}

// transferLedger adapts the transfer journal to the handler. Its entries have the handler's fields, so they convert
// without copying.
type transferLedger struct {
	journal *transferjournal.Journal
}

// Get returns the journaled entry of one action on one item.
func (l transferLedger) Get(ctx context.Context, transfer, item, action string) (hostworker.TransferEntry, bool, error) {
	e, ok, err := l.journal.Get(ctx, transfer, item, action)
	return hostworker.TransferEntry(e), ok, err
}

// Put journals one entry durably.
func (l transferLedger) Put(ctx context.Context, transfer, item, action string, e hostworker.TransferEntry) error {
	return l.journal.Put(ctx, transfer, item, action, transferjournal.Entry(e))
}

// Lock holds one session item until the returned function is called.
func (l transferLedger) Lock(ctx context.Context, kind, ref string) (func(), error) {
	return l.journal.Lock(ctx, kind, ref)
}
