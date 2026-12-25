package hostworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

// Worker transfer command kinds of the Orchestrator. Each command carries exactly one item; the host builds its own
// paths from the identifiers and never takes an address from the command.
const (
	CommandTransferExport = "transfer_export"
	CommandTransferImport = "transfer_import"
	CommandTransferRemove = "transfer_remove"
)

// IsTransferCommand reports whether kind is a worker transfer command.
func IsTransferCommand(kind string) bool {
	return kind == CommandTransferExport || kind == CommandTransferImport || kind == CommandTransferRemove
}

// Actions, outcomes, journal states and sides of a worker transfer, as the receipt and the journal spell them.
const (
	actionExport       = "export"
	actionImport       = "import"
	actionRemoveSource = "remove_source"
	actionRemoveTarget = "remove_target"

	outcomeCompleted = "completed"
	outcomeAbsent    = "absent"

	stateIntent   = "intent"
	stateExported = "exported"
	stateRefused  = "refused"
	stateAbsent   = "absent"
	// An import is journaled intent_download while the archive is fetched, which the launcher never sees, and
	// intent_import from the moment the launcher may start it. Only intent_import can have placed content.
	stateIntentDownload = "intent_download"
	stateIntentImport   = "intent_import"
	stateCompleted      = "completed"

	sideSource = "source"
	sideTarget = "target"
)

// Safe failure reasons of a worker transfer. The launcher's words and any path never reach a report.
const (
	reasonInvalidArgs         = "invalid_args"
	reasonBusy                = "busy"
	reasonLocalFailed         = "local_failed"
	reasonOutcomeUnknown      = "outcome_unknown"
	reasonLauncherRefused     = "launcher_refused"
	reasonLauncherFailed      = "launcher_failed"
	reasonDestinationRefused  = "destination_refused"
	reasonDestinationUnproven = "destination_unproven"
	reasonUploadFailed        = "upload_failed"
	reasonDownloadFailed      = "download_failed"
	reasonArchiveMismatch     = "archive_mismatch"
	reasonArchiveChanged      = "archive_changed"
	reasonArchiveConflict     = "archive_conflict"
	reasonTransferRemoved     = "transfer_removed"
)

// TransferConfig wires the worker transfer handler. Layout reports whether the host runs the production layout (see
// [ProductionLayout]); without it the host never announces worker_transfer_v1.
type TransferConfig struct {
	// StateRoot is the absolute HOST_STATE_ROOT; the transfer folders and the journal live beneath it.
	StateRoot string
	// Layout reports whether StateRoot is the production root.
	Layout   bool
	Launcher TransferLauncher
	Archives ArchiveStore
	Ledger   TransferLedger
	Contract TransferContract
}

// TransferWorker executes the worker transfer commands of the Orchestrator one item at a time (IMPL-059 B5b-2). Each
// command settles with one terminal report whose Result is the receipt of its item. Operations on one session item
// are serialized by the ledger, across command ids and restarts.
type TransferWorker struct {
	cfg TransferConfig
}

// NewTransferWorker checks cfg and returns the worker transfer handler. Every consumer is required.
func NewTransferWorker(cfg TransferConfig) (*TransferWorker, error) {
	if !filepath.IsAbs(cfg.StateRoot) || cfg.Launcher == nil || cfg.Archives == nil || cfg.Ledger == nil || cfg.Contract == nil {
		return nil, errors.New("worker transfer needs an absolute state root, a launcher, archives, a ledger and a contract")
	}
	return &TransferWorker{cfg: cfg}, nil
}

// ProductionLayout reports whether state is the production state root, which fixes the launcher's session folder too.
func ProductionLayout(state string) bool {
	return filepath.Clean(state) == ProductionStateRoot
}

// Ready implements [TransferReadiness]. The host is ready only with the production layout and a launcher that answers
// the session transfer contract; a failed probe is not ready.
func (t *TransferWorker) Ready(ctx context.Context) bool {
	if !t.cfg.Layout {
		return false
	}
	ok, err := t.cfg.Contract.SessionTransferContract(ctx)
	return err == nil && ok
}

// transferArgs is the argument document of a worker transfer command.
type transferArgs struct {
	V          int            `json:"v"`
	TransferID string         `json:"transferId"`
	Items      []transferItem `json:"items"`
}

// transferItem is the one item of a command. MaxBytes and Deny belong to an export, SHA256 and Size to an import and to a
// target remove, and Side to a remove.
type transferItem struct {
	ItemID   string   `json:"itemId"`
	Kind     string   `json:"kind"`
	Ref      string   `json:"ref"`
	Fence    int64    `json:"fence"`
	MaxBytes int64    `json:"maxBytes"`
	Deny     []string `json:"deny"`
	SHA256   string   `json:"sha256"`
	Size     int64    `json:"size"`
	Side     string   `json:"side"`
}

// transferReceipt is the Result of a worker transfer command: the item and what became of it.
type transferReceipt struct {
	V          int                   `json:"v"`
	TransferID string                `json:"transferId"`
	Items      []transferReceiptItem `json:"items"`
}

// transferReceiptItem is one settled item of a receipt. Reason is set only for a failure.
type transferReceiptItem struct {
	ItemID  string `json:"itemId"`
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Fence   int64  `json:"fence"`
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Reason  string `json:"reason"`
}

// transferOutcome is what one item settled to: its action, then either its outcome or a safe reason for the failure.
type transferOutcome struct {
	action  string
	outcome string
	sha256  string
	size    int64
	reason  string
}

// Handle implements [ports.CommandHandler] for the worker transfer commands.
func (t *TransferWorker) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	a, it, ok := parseTransfer(cmd)
	if !ok {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: reasonInvalidArgs})
		return
	}
	out := t.execute(ctx, cmd, a.TransferID, it)
	raw, err := json.Marshal(transferReceipt{V: wire.Version, TransferID: a.TransferID, Items: []transferReceiptItem{{
		ItemID: it.ItemID, Kind: it.Kind, Ref: it.Ref, Fence: it.Fence, Action: out.action, Outcome: out.outcome,
		SHA256: out.sha256, Size: out.size, Reason: out.reason,
	}}})
	if err != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: reasonLocalFailed})
		return
	}
	if out.reason != "" {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: out.reason, Result: raw})
		return
	}
	report(ports.HostCommandUpdate{State: ports.CommandCompleted, Result: raw})
}

// execute runs the action of cmd on its item.
func (t *TransferWorker) execute(ctx context.Context, cmd ports.HostCommand, transfer string, it transferItem) transferOutcome {
	switch cmd.Kind {
	case CommandTransferExport:
		return t.exportItem(ctx, cmd.ID, transfer, it)
	case CommandTransferImport:
		return t.importItem(ctx, cmd.ID, transfer, it)
	default:
		return t.removeItem(ctx, cmd.ID, transfer, it)
	}
}

// parseTransfer decodes the single item of a command and checks the identifiers and the fields its kind needs. The
// item id must be the hash of kind and ref, so a command cannot name a path of its own.
func parseTransfer(cmd ports.HostCommand) (transferArgs, transferItem, bool) {
	var a transferArgs
	dec := json.NewDecoder(bytes.NewReader(cmd.Args))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil || len(a.Items) != 1 || wire.CheckVersion(a.V) != nil || uuid.Validate(a.TransferID) != nil {
		return transferArgs{}, transferItem{}, false
	}
	it := a.Items[0]
	if (it.Kind != "binding" && it.Kind != "work_session") || it.Ref == "" || it.Fence < 1 || it.ItemID != transferv1.ItemID(it.Kind, it.Ref) {
		return transferArgs{}, transferItem{}, false
	}
	var ok bool
	switch cmd.Kind {
	case CommandTransferExport:
		ok = it.MaxBytes >= 1 && validDeny(it.Deny)
	case CommandTransferImport:
		ok = it.Size >= 1 && transferv1.ValidDigest(it.SHA256)
	case CommandTransferRemove:
		// A copy removal proves the copy with the archive it names, so it carries the size the download needs.
		ok = it.Side == sideSource || (it.Side == sideTarget && transferv1.ValidDigest(it.SHA256) && it.Size >= 1)
	}
	return a, it, ok
}

// validDeny reports whether every name in deny is a provider the launcher can deny.
func validDeny(deny []string) bool {
	for _, provider := range deny {
		if provider != "claude" && provider != "codex" {
			return false
		}
	}
	return true
}

// transferDir returns the folder of one transfer under the state root, created with mode 0700.
func (t *TransferWorker) transferDir(transfer string) (string, error) {
	dir := filepath.Join(t.cfg.StateRoot, "transfer", transfer)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create transfer folder: %w", err)
	}
	return dir, nil
}

// exportItem packs the item into its archive and uploads it. A journaled upload with the same fence is reported again
// and never exported twice; an archive that was exported but not acknowledged is uploaded again as it is.
func (t *TransferWorker) exportItem(ctx context.Context, commandID, transfer string, it transferItem) transferOutcome {
	out := transferOutcome{action: actionExport}
	unlock, err := t.cfg.Ledger.Lock(ctx, it.Kind, it.Ref)
	if err != nil {
		out.reason = reasonBusy
		return out
	}
	defer unlock()
	prev, seen, err := t.cfg.Ledger.Get(ctx, transfer, it.ItemID, actionExport)
	if err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	dir, err := t.transferDir(transfer)
	if err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	archive := filepath.Join(dir, it.ItemID+".tar")
	same := seen && prev.Fence == it.Fence
	if same && prev.State == stateCompleted {
		removeArchive(archive)
		out.outcome, out.sha256, out.size = outcomeCompleted, prev.SHA256, prev.Size
		return out
	}
	sha, size := prev.SHA256, prev.Size
	if !same || prev.State != stateExported || !fileMatches(archive, sha, size) {
		expect := ""
		if same {
			expect = prev.SHA256
		}
		var reason string
		sha, size, reason = t.exportArchive(ctx, transfer, it, archive, expect)
		if reason != "" {
			out.reason = reason
			return out
		}
	}
	durable := context.WithoutCancel(ctx)
	rec, err := t.cfg.Archives.UploadArchive(ctx, transfer, it.ItemID, commandID, it.Fence, archive)
	if err != nil {
		out.reason = reasonUploadFailed
		return out
	}
	if rec.SHA256 != sha || rec.Size != size {
		out.reason = reasonArchiveMismatch
		return out
	}
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionExport, TransferEntry{State: stateCompleted, Fence: it.Fence, SHA256: sha, Size: size}); err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	removeArchive(archive)
	out.outcome, out.sha256, out.size = outcomeCompleted, sha, size
	return out
}

// exportArchive has the launcher write the archive of the item and journals its digest before the upload. expect is
// the digest a previous attempt with the same fence journaled; an archive that differs from it is refused, because the
// Orchestrator may already hold the earlier one.
func (t *TransferWorker) exportArchive(ctx context.Context, transfer string, it transferItem, archive, expect string) (sha string, size int64, reason string) {
	durable := context.WithoutCancel(ctx)
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionExport, TransferEntry{State: stateIntent, Fence: it.Fence, SHA256: expect}); err != nil {
		return "", 0, reasonLocalFailed
	}
	removeArchive(archive)
	got, err := t.cfg.Launcher.Export(ctx, it.Kind, it.Ref, archive, it.Deny, it.MaxBytes)
	if err != nil {
		removeArchive(archive)
		return "", 0, launcherReason(err, reasonLauncherRefused)
	}
	sha, size, err = hashFile(archive)
	if err != nil {
		removeArchive(archive)
		return "", 0, reasonLocalFailed
	}
	if size != got.Archive || sha != got.SHA256 {
		removeArchive(archive)
		return "", 0, reasonArchiveMismatch
	}
	if expect != "" && sha != expect {
		removeArchive(archive)
		return "", 0, reasonArchiveChanged
	}
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionExport, TransferEntry{State: stateExported, Fence: it.Fence, SHA256: sha, Size: size}); err != nil {
		removeArchive(archive)
		return "", 0, reasonLocalFailed
	}
	return sha, size, ""
}

// importItem downloads the archive, checks it, and has the launcher unpack it. A journaled import of the same archive is
// reported again. An item removed on this host is never imported again, and a destination that is not this transfer's
// is refused without any change.
func (t *TransferWorker) importItem(ctx context.Context, commandID, transfer string, it transferItem) transferOutcome {
	out := transferOutcome{action: actionImport, sha256: it.SHA256, size: it.Size}
	unlock, err := t.cfg.Ledger.Lock(ctx, it.Kind, it.Ref)
	if err != nil {
		out.reason = reasonBusy
		return out
	}
	defer unlock()
	for _, action := range []string{actionRemoveSource, actionRemoveTarget} {
		_, seen, err := t.cfg.Ledger.Get(ctx, transfer, it.ItemID, action)
		if err != nil {
			out.reason = reasonLocalFailed
			return out
		}
		if seen {
			out.reason = reasonTransferRemoved
			return out
		}
	}
	prev, seen, err := t.cfg.Ledger.Get(ctx, transfer, it.ItemID, actionImport)
	if err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	if seen && prev.State != stateRefused && prev.SHA256 != it.SHA256 {
		out.reason = reasonArchiveConflict
		return out
	}
	if seen && prev.State == stateCompleted {
		out.outcome = outcomeCompleted
		return out
	}
	dir, err := t.transferDir(transfer)
	if err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	archive := filepath.Join(dir, it.ItemID+".tar")
	durable := context.WithoutCancel(ctx)
	// An earlier attempt that may have reached the launcher keeps that possibility, so a remove still asks it: only a
	// refusal or a journal that never reached the launcher (intent_download) lets this attempt start from a clean state.
	state := stateIntentDownload
	if seen && prev.State != stateRefused && prev.State != stateIntentDownload {
		state = stateIntentImport
	}
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionImport, TransferEntry{State: state, Fence: it.Fence, SHA256: it.SHA256, Size: it.Size}); err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	// A leftover file of an earlier attempt is never imported: the download writes the verified bytes anew.
	removeArchive(archive)
	if err := t.cfg.Archives.DownloadArchive(ctx, transfer, it.ItemID, commandID, it.Fence, it.SHA256, it.Size, archive); err != nil {
		removeArchive(archive)
		out.reason = reasonDownloadFailed
		return out
	}
	// The launcher runs only once its intent is durable: a verb cut off or busy from here on may have placed content.
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionImport, TransferEntry{State: stateIntentImport, Fence: it.Fence, SHA256: it.SHA256, Size: it.Size}); err != nil {
		removeArchive(archive)
		out.reason = reasonLocalFailed
		return out
	}
	got, err := t.cfg.Launcher.Import(ctx, it.Kind, it.Ref, archive, it.Size)
	removeArchive(archive)
	if err != nil {
		if errors.Is(err, ErrLauncherRefused) {
			// A refused import changed nothing; the mark keeps a later remove from deleting the foreign content.
			if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionImport, TransferEntry{State: stateRefused, Fence: it.Fence, SHA256: it.SHA256, Size: it.Size}); err != nil {
				out.reason = reasonLocalFailed
				return out
			}
		}
		out.reason = launcherReason(err, reasonDestinationRefused)
		return out
	}
	if got.SHA256 != it.SHA256 {
		out.reason = reasonArchiveMismatch
		return out
	}
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionImport, TransferEntry{State: stateCompleted, Fence: it.Fence, SHA256: it.SHA256, Size: it.Size}); err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	out.outcome = outcomeCompleted
	return out
}

// removeItem removes the item on its side. The tombstone is written before the launcher acts, so a late import of the
// item is refused. A target copy is removed only when this transfer's import placed it, which targetOwned proves.
func (t *TransferWorker) removeItem(ctx context.Context, commandID, transfer string, it transferItem) transferOutcome {
	action := actionRemoveSource
	out := transferOutcome{action: actionRemoveSource}
	if it.Side == sideTarget {
		action = actionRemoveTarget
		out = transferOutcome{action: actionRemoveTarget, sha256: it.SHA256, size: it.Size}
	}
	unlock, err := t.cfg.Ledger.Lock(ctx, it.Kind, it.Ref)
	if err != nil {
		out.reason = reasonBusy
		return out
	}
	defer unlock()
	owned := true
	if it.Side == sideTarget {
		var reason string
		if owned, reason = t.targetOwned(ctx, commandID, transfer, it); reason != "" {
			out.reason = reason
			return out
		}
	}
	durable := context.WithoutCancel(ctx)
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, action, TransferEntry{State: stateIntent, Fence: it.Fence}); err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	if !owned {
		if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, action, TransferEntry{State: stateAbsent, Fence: it.Fence}); err != nil {
			out.reason = reasonLocalFailed
			return out
		}
		out.outcome = outcomeAbsent
		return out
	}
	got, err := t.cfg.Launcher.Remove(ctx, it.Kind, it.Ref)
	if err != nil {
		out.reason = launcherReason(err, reasonLauncherRefused)
		if errors.Is(err, ErrLauncherBusy) {
			out.reason = reasonBusy
		}
		return out
	}
	state := stateCompleted
	out.outcome = outcomeCompleted
	if got.Absent {
		state, out.outcome = stateAbsent, outcomeAbsent
	}
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, action, TransferEntry{State: state, Fence: it.Fence}); err != nil {
		out.reason = reasonLocalFailed
		return out
	}
	return out
}

// targetOwned reports whether the journal proves that this transfer placed the copy of the item on the target. A
// completed import did. An import the launcher never started (intent_download) or refused placed nothing. Any other
// state may have been placed by a verb that was cut off or is still running, so the launcher is asked. A non-empty
// reason ends the removal without touching the target.
func (t *TransferWorker) targetOwned(ctx context.Context, commandID, transfer string, it transferItem) (owned bool, reason string) {
	imp, seen, err := t.cfg.Ledger.Get(ctx, transfer, it.ItemID, actionImport)
	if err != nil {
		return false, reasonLocalFailed
	}
	if seen && imp.State != stateRefused && imp.SHA256 != it.SHA256 {
		return false, reasonArchiveConflict
	}
	switch {
	case !seen, imp.State == stateRefused, imp.State == stateIntentDownload:
		return false, ""
	case imp.State == stateCompleted:
		return true, ""
	default:
		return t.probeImport(ctx, commandID, transfer, it)
	}
}

// probeImport asks the launcher whether the archive of the item is in place from an import that may have started. The
// launcher answers already only for an archive it placed, or finished placing, from these bytes, and done when it places
// them now; either answer proves the copy is this transfer's, and the import is then journaled completed. The archive is
// fetched again for the probe. A busy launcher, a cut-off verb, a refusal or a failure proves nothing: the copy stays,
// and the reason is reported.
func (t *TransferWorker) probeImport(ctx context.Context, commandID, transfer string, it transferItem) (owned bool, reason string) {
	dir, err := t.transferDir(transfer)
	if err != nil {
		return false, reasonLocalFailed
	}
	archive := filepath.Join(dir, it.ItemID+".tar")
	removeArchive(archive)
	if err := t.cfg.Archives.DownloadArchive(ctx, transfer, it.ItemID, commandID, it.Fence, it.SHA256, it.Size, archive); err != nil {
		removeArchive(archive)
		return false, reasonDestinationUnproven
	}
	got, err := t.cfg.Launcher.Import(ctx, it.Kind, it.Ref, archive, it.Size)
	removeArchive(archive)
	switch {
	case errors.Is(err, ErrLauncherBusy):
		return false, reasonBusy
	case errors.Is(err, ErrLauncherNotRun):
		return false, reasonOutcomeUnknown
	case err != nil:
		return false, reasonDestinationUnproven
	case got.SHA256 != it.SHA256:
		return false, reasonArchiveMismatch
	}
	durable := context.WithoutCancel(ctx)
	if err := t.cfg.Ledger.Put(durable, transfer, it.ItemID, actionImport, TransferEntry{State: stateCompleted, Fence: it.Fence, SHA256: it.SHA256, Size: it.Size}); err != nil {
		return false, reasonLocalFailed
	}
	return true, ""
}

// launcherReason maps a launcher error to the safe reason of a report. A verb that was cut off, or found the item busy,
// has an unknown outcome; refused is the reason for a refusal, which changed nothing.
func launcherReason(err error, refused string) string {
	switch {
	case errors.Is(err, ErrLauncherNotRun), errors.Is(err, ErrLauncherBusy):
		return reasonOutcomeUnknown
	case errors.Is(err, ErrLauncherRefused):
		return refused
	default:
		return reasonLauncherFailed
	}
}

// hashFile returns the SHA-256 digest and the size of the file at path.
func hashFile(path string) (sha string, n int64, err error) {
	f, err := os.Open(path) //nolint:gosec // the archive of this host's transfer folder
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err = io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// fileMatches reports whether the file at path is an archive of digest and size.
func fileMatches(path, digest string, size int64) bool {
	if digest == "" {
		return false
	}
	sha, n, err := hashFile(path)
	return err == nil && sha == digest && n == size
}

// removeArchive deletes a local archive of this host. A file that cannot be removed is replaced by the next attempt
// before it is used, so the failure is not reported.
func removeArchive(path string) {
	_ = os.Remove(path)
}
