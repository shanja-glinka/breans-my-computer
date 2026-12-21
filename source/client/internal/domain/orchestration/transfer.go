package orchestration

import (
	"errors"
	"slices"
	"time"
)

// TransferState is the state of a worker-to-worker transfer (orchestrator.worker_transfers.state).
// The transfer moves its items from the source worker to the target one. done and cancelled are
// final; failed is final for the steps but can still be cancelled while nothing was rebound (design B5, P8).
type TransferState string

// The states of a transfer, in the order a successful one takes them.
const (
	TransferExporting  TransferState = "exporting"
	TransferImporting  TransferState = "importing"
	TransferRebinding  TransferState = "rebinding"
	TransferCleaning   TransferState = "cleaning"
	TransferDone       TransferState = "done"
	TransferCancelling TransferState = "cancelling"
	TransferCancelled  TransferState = "cancelled"
	TransferFailed     TransferState = "failed"
)

// TransferItemKind is the kind of an item of a transfer.
type TransferItemKind string

// The kinds of a transfer item: a session binding (its ref is the binding id) and a work-session
// tree (its ref is the effective workspace key).
const (
	TransferItemBinding     TransferItemKind = "binding"
	TransferItemWorkSession TransferItemKind = "work_session"
)

// TransferItemState is the state of one item of a transfer (orchestrator.worker_transfer_items.state).
type TransferItemState string

// The states of a transfer item. rebound, skipped, superseded, failed and released are final for the
// item; what is still to remove is recorded by the cleanup facts, not by a further state.
const (
	TransferItemPending    TransferItemState = "pending"
	TransferItemExported   TransferItemState = "exported"
	TransferItemImported   TransferItemState = "imported"
	TransferItemRebound    TransferItemState = "rebound"
	TransferItemSkipped    TransferItemState = "skipped"
	TransferItemSuperseded TransferItemState = "superseded"
	TransferItemFailed     TransferItemState = "failed"
	TransferItemReleased   TransferItemState = "released"
)

// CleanupFact is a fact the cleanup of a transfer records for one item: its data is off the source, its
// copy is off the target, or its staging files are gone (design B5, the cleanup paths).
type CleanupFact string

// The cleanup facts of a transfer item.
const (
	CleanupSourceRemoved  CleanupFact = "source_removed"
	CleanupTargetRemoved  CleanupFact = "target_removed"
	CleanupStagingRemoved CleanupFact = "staging_removed"
)

// TransferFeature is the capability a worker announces to take part in a transfer. A worker without it
// cannot give data away or take it (design B5, P11).
const TransferFeature = "worker_transfer_v1"

// TransferSeenWithin is how recently a target must have registered to take an import, the same
// window as the work-session host seen default (ORCH_WORK_SESSION_HOST_SEEN).
const TransferSeenWithin = time.Minute

// hostStateActive is the admission state of a connected worker (hosts.state).
const hostStateActive = "active"

// TransferHost is what a transfer reads of a worker: its kind and admission flags, its
// registration (the state, the last sight and the features its executors announce) and the
// providers it allows. Features are the capabilities of all its executors, flattened.
type TransferHost struct {
	ID               string
	Kind             string
	Enabled          bool
	Lifecycle        string
	State            string
	LastSeenAt       time.Time
	Features         []string
	AllowedProviders []string
}

// SourceEligible reports whether a worker may give its data away: a main or shared worker that is
// disabled, not being deleted, and announces [TransferFeature] (design B5, decision 1 and P11). The
// feature is needed on the source too, because its launcher must export the layout the transfer reads.
// An enabled worker is first disabled, which stops its work and pauses its agents.
func SourceEligible(h TransferHost) bool {
	return transferKind(h.Kind) && !h.Enabled && h.Lifecycle == LifecycleActive &&
		slices.Contains(h.Features, TransferFeature)
}

// TargetEligible reports whether a worker may take an import: a main or shared worker that is not
// being deleted, is connected (state active), registered within seenWithin before now, and announces
// [TransferFeature]. Whether it is enabled does not matter: an import happens while the worker is
// disabled (design B5, P5).
func TargetEligible(h TransferHost, now time.Time, seenWithin time.Duration) bool {
	return transferKind(h.Kind) && h.Lifecycle == LifecycleActive && h.State == hostStateActive &&
		!h.LastSeenAt.IsZero() && now.Sub(h.LastSeenAt) <= seenWithin && slices.Contains(h.Features, TransferFeature)
}

// ProviderAllowed reports whether provider may run on a worker that allows the providers in allowed.
// An empty list allows every provider.
func ProviderAllowed(allowed []string, provider string) bool {
	return len(allowed) == 0 || slices.Contains(allowed, provider)
}

// CanMoveTransfer reports whether a transfer may go from one state to another. Once the rebind has
// committed, a transfer in cleaning can only end done: an error keeps it cleaning, and the cleanup is
// retried (design B5, P8). A failed transfer may only go on to cancelling.
func CanMoveTransfer(from, to TransferState) bool {
	switch from {
	case TransferExporting:
		return to == TransferImporting || to == TransferCancelling || to == TransferFailed
	case TransferImporting:
		return to == TransferRebinding || to == TransferCancelling || to == TransferFailed
	case TransferRebinding:
		return to == TransferCleaning || to == TransferFailed
	case TransferCleaning:
		return to == TransferDone
	case TransferCancelling:
		return to == TransferCancelled || to == TransferFailed
	case TransferFailed:
		return to == TransferCancelling
	}
	return false
}

// CanCancelTransfer reports whether a cancel may be asked in state. It may be asked while the transfer
// is exporting or importing, and after a failure that came before the rebind. rebindCommitted says whether
// the transfer's bindings and trees already name the target (its rebind_committed): once they do, nothing
// can be taken back, so such a transfer cannot be cancelled (design B5, decision 9 and P8).
func CanCancelTransfer(state TransferState, rebindCommitted bool) bool {
	switch state {
	case TransferExporting, TransferImporting, TransferFailed:
		return !rebindCommitted
	}
	return false
}

// CanMoveItem reports whether an item may go from one state to another. An imported item is rebound,
// superseded or skipped by the rebind, or failed when its step cannot finish. A skipped item (its target
// lacks the provider or the principal) stays on the source; its copy comes off the target in the
// cleanup. Final states move nowhere.
func CanMoveItem(from, to TransferItemState) bool {
	switch from {
	case TransferItemPending:
		return to == TransferItemExported || to == TransferItemSkipped || to == TransferItemFailed
	case TransferItemExported:
		return to == TransferItemImported || to == TransferItemFailed
	case TransferItemImported:
		return to == TransferItemRebound || to == TransferItemSuperseded || to == TransferItemSkipped ||
			to == TransferItemFailed
	}
	return false
}

// CanMarkCleanup reports whether a cleanup fact may be recorded for item (design B5, the cleanup paths).
// The data on the source goes once the item is rebound, superseded or released. The copy on the target
// goes for any item that has one ([TransferItem.TargetCopy]) except a rebound one, whose copy is its data.
// The staging files go for an item that may have staged them ([mayHaveStaging]). A pending item with
// nothing uploaded has nothing to clean.
func CanMarkCleanup(fact CleanupFact, item TransferItem) bool {
	switch fact {
	case CleanupSourceRemoved:
		return item.State == TransferItemRebound || item.State == TransferItemSuperseded || item.State == TransferItemReleased
	case CleanupTargetRemoved:
		return item.TargetCopy && item.State != TransferItemRebound
	case CleanupStagingRemoved:
		return mayHaveStaging(item)
	}
	return false
}

// mayHaveStaging reports whether an item may have staged files. An item from exported on has (a skipped or
// failed one counts as staged even when it never uploaded, so its staging can always be marked and the rule
// cannot stall a transfer). A pending item has once its first upload was accepted, which records its size or
// sha256. A released item never staged.
func mayHaveStaging(item TransferItem) bool {
	switch item.State {
	case TransferItemExported, TransferItemImported, TransferItemRebound, TransferItemSkipped,
		TransferItemSuperseded, TransferItemFailed:
		return true
	case TransferItemPending:
		return item.Size != nil || item.SHA256 != ""
	}
	return false
}

// cleanupDuty is what an item must have removed before its transfer may end: its data on the source, its
// copy on the target, its staging files.
type cleanupDuty struct{ source, target, staging bool }

// CleanupConfirmed reports whether the cleanup an item needs is confirmed for a transfer to end in final
// (design B5, the cleanup paths). One table serves both ends. "copy" is the item's target copy
// ([TransferItem.TargetCopy]) and "staging" its staged files ([mayHaveStaging]). A cell lists what must be
// removed; a dash means the item may not be in that state at that end, so the transfer does not end:
//
//	state       done                        cancelled
//	rebound     source, staging             -
//	released    source                      -
//	superseded  source, copy, staging       -
//	skipped     copy, staging               copy, staging
//	failed      copy, staging               copy, staging
//	imported    -                           copy, staging
//	exported    -                           copy, staging
//	pending     -                           staging, once an upload was accepted
//
// A rebound copy is the item's data, so it is never removed on done. A cancel moves nothing back, so the
// source is no duty of a cancelled transfer, and a rebound, released or superseded item (which exists only
// once the rebind committed) is not confirmed for it.
func CleanupConfirmed(item TransferItem, final TransferState) bool {
	duty, ok := cleanupDutyOf(item, final)
	if !ok {
		return false
	}
	return (!duty.source || item.SourceRemoved) && (!duty.target || item.TargetRemoved) && (!duty.staging || item.StagingRemoved)
}

// cleanupDutyOf returns the duties of item for a transfer to end in final, and false when the item's state
// is not one the transfer may end with (see [CleanupConfirmed] for the table).
func cleanupDutyOf(item TransferItem, final TransferState) (cleanupDuty, bool) {
	switch final {
	case TransferDone:
		switch item.State {
		case TransferItemRebound:
			return cleanupDuty{source: true, staging: mayHaveStaging(item)}, true
		case TransferItemReleased:
			return cleanupDuty{source: true}, true
		case TransferItemSuperseded:
			return cleanupDuty{source: true, target: item.TargetCopy, staging: mayHaveStaging(item)}, true
		case TransferItemSkipped, TransferItemFailed:
			return cleanupDuty{target: item.TargetCopy, staging: mayHaveStaging(item)}, true
		}
	case TransferCancelled:
		switch item.State {
		case TransferItemPending, TransferItemExported, TransferItemImported, TransferItemSkipped, TransferItemFailed:
			// An exported item owes its copy only when an import may have left one; the copy is then removed, and
			// its absent answer settles the duty all the same.
			return cleanupDuty{target: item.TargetCopy, staging: mayHaveStaging(item)}, true
		}
	}
	return cleanupDuty{}, false
}

// CanFinishTransfer reports whether tr may end in final. The step must be one [CanMoveTransfer] allows.
// Done needs the rebind committed; cancelled needs it not committed; both need every item's cleanup
// confirmed (see [CleanupConfirmed]). Failed needs nothing beyond its step.
func CanFinishTransfer(tr WorkerTransfer, final TransferState) bool {
	if !CanMoveTransfer(tr.State, final) {
		return false
	}
	switch final {
	case TransferFailed:
		return true
	case TransferDone:
		if !tr.RebindCommitted {
			return false
		}
	case TransferCancelled:
		if tr.RebindCommitted {
			return false
		}
	default:
		return false
	}
	for _, item := range tr.Items {
		if !CleanupConfirmed(item, final) {
			return false
		}
	}
	return true
}

// BindingUnchanged reports whether a binding item still stands where it was selected: its pin, its
// session epoch and its generation are the recorded ones (design B5, P6). A binding that moved on is
// superseded rather than rebound. It is false for a work-session item, which records none.
func BindingUnchanged(item TransferItem, pinned, epoch string, generation int64) bool {
	return item.Kind == TransferItemBinding && item.RecordedPinnedHostID == pinned &&
		item.RecordedSessionEpoch == epoch && item.RecordedGeneration != nil && *item.RecordedGeneration == generation
}

// SafeTransferReason reports whether reason is a safe code for a failed transfer or a skipped item: a
// non-empty run of at most 64 lower-case letters and underscores. It never carries machine text.
func SafeTransferReason(reason string) bool {
	if reason == "" || len(reason) > 64 {
		return false
	}
	for _, r := range reason {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	return true
}

// transferKind reports whether a host kind may take part in a transfer: the main and the shared workers.
func transferKind(kind string) bool {
	return kind == HostKindMain || kind == HostKindShared
}

// TransferCode is the safe code of a refused transfer step. It is the only text such an error carries.
type TransferCode string

// The codes a transfer step can be refused with.
const (
	// TransferSourceBusy means the source is not quiet enough to give its data away: it holds
	// unsettled attempts, live work sessions, or bindings in busy or needs_recovery.
	TransferSourceBusy TransferCode = "source_busy"
	// TransferTargetUnavailable means the target is not connected, was not seen recently, does not
	// announce [TransferFeature], or is being deleted.
	TransferTargetUnavailable TransferCode = "target_unavailable"
	// TransferBadState means a worker is not in the state the step needs, or it already takes part
	// in another transfer.
	TransferBadState TransferCode = "bad_state"
	// TransferBadArgs means the request itself is not valid: the id is not a UUID, or the source and
	// the target are the same worker.
	TransferBadArgs TransferCode = "bad_args"
)

// TransferError is a refused transfer step. It carries a [TransferCode] and nothing else, so it is
// safe to log and to return to a caller.
type TransferError struct{ Code TransferCode }

// Error returns the safe code.
func (e *TransferError) Error() string { return "transfer " + string(e.Code) }

// NewTransferError builds the error of a code.
func NewTransferError(code TransferCode) error { return &TransferError{Code: code} }

// TransferCodeOf returns the transfer code carried by err, or false when err carries none.
func TransferCodeOf(err error) (TransferCode, bool) {
	if e, ok := errors.AsType[*TransferError](err); ok {
		return e.Code, true
	}
	return "", false
}

// WorkerTransfer is a transfer and its items as the store reads them. CancelledBy is set once a
// cancel is asked; Error is a safe code and empty while the transfer is not failed. RebindCommitted
// is set once the rebind moved the bindings and trees onto the target. Fence rises at every claim of
// the transfer by its runner; LeaseOwner and LeaseUntil name that claim and bound it (LeaseUntil is nil
// when no lease is currently held).
type WorkerTransfer struct {
	ID              string
	Source          string
	Target          string
	State           TransferState
	RebindCommitted bool
	CreatedBy       string
	CancelledBy     string
	Error           string
	Fence           int64
	LeaseOwner      string
	LeaseUntil      *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Items           []TransferItem
}

// TransferItem is one item of a transfer, fixed when the transfer starts (a released binding is
// recorded by the rebind). A binding item records the pin, the epoch and the generation it was
// selected with (empty or nil when the item is a work-session one, which records none). Size and SHA256
// are set by the first accepted upload. SourceRemoved, TargetRemoved and StagingRemoved are the
// cleanup facts (see [CleanupFact]). TargetCopy is set once the item was imported, so a copy sits on the
// target. It is set too once an import that may have run on the target ended without a completed receipt
// (it expired, its outcome is unknown, or the host had taken it): the copy may sit there, so it is due for
// removal, and the removal's absent answer settles it. It stays set whatever the item's later state.
type TransferItem struct {
	Kind                 TransferItemKind
	Ref                  string
	Provider             string
	RecordedPinnedHostID string
	RecordedSessionEpoch string
	RecordedGeneration   *int64
	Size                 *int64
	SHA256               string
	State                TransferItemState
	Reason               string
	SourceRemoved        bool
	TargetRemoved        bool
	StagingRemoved       bool
	TargetCopy           bool
	Fence                int64
	LeaseOwner           string
	LeaseExpiresAt       *time.Time
	CommandID            string
	// CommandState is the state of the host command the item carries; empty when it carries none. Only
	// the store's ItemsNeedingAction sets it.
	CommandState string
	Tries        int
}

// TransferAction is the host step an item of a transfer takes: the export of its archive, the import of
// that archive on the target, or the removal of its data on the source or of its copy on the target.
type TransferAction string

// The actions of a transfer item's host command.
const (
	TransferActionExport       TransferAction = "export"
	TransferActionImport       TransferAction = "import"
	TransferActionRemoveSource TransferAction = "remove_source"
	TransferActionRemoveTarget TransferAction = "remove_target"
)

// TransferCommand is what the Orchestrator asks a host to do with one item of a transfer. Host is the
// worker that runs it: the source for an export and for a source removal, the target for an import and
// for a copy removal. MaxBytes bounds the archive of an export and an import. Deny lists the providers the
// target does not take, which the export leaves out. The store fills in the items' hash and size from the
// item itself.
type TransferCommand struct {
	Kind     TransferItemKind
	Ref      string
	Action   TransferAction
	Host     string
	MaxBytes int64
	Deny     []string
}

// Errors of the transfer runner's command and receipt steps. None carries machine text.
var (
	// ErrTransferCommandLive means the item already carries a host command that has not ended, so a new
	// command for it is refused until that one ends.
	ErrTransferCommandLive = errors.New("transfer item already has a live command")
	// ErrTransferTriesExhausted means the item has used the configured number of tries for its step; the
	// runner marks the item failed instead of sending another command.
	ErrTransferTriesExhausted = errors.New("transfer item has no tries left")
	// ErrTransferReceiptMismatch means a receipt does not describe the immutable arguments of the command it
	// was reported for, or does not agree with the item it names. The receipt changes nothing.
	ErrTransferReceiptMismatch = errors.New("transfer receipt does not match its command")
)

// CanEnqueueTransferAction reports whether a host command for action may be sent for item of tr. An export
// takes a pending item while the transfer exports; an import takes an exported item while it imports; a
// removal takes an item whose data or copy the cleanup still has to take off, while the transfer cleans
// (source) or cleans and cancels (target). The host and the lease are checked by the store.
func CanEnqueueTransferAction(tr WorkerTransfer, item TransferItem, action TransferAction) bool {
	switch action {
	case TransferActionExport:
		return tr.State == TransferExporting && item.State == TransferItemPending
	case TransferActionImport:
		return tr.State == TransferImporting && item.State == TransferItemExported
	case TransferActionRemoveSource:
		return tr.State == TransferCleaning && !item.SourceRemoved && CanMarkCleanup(CleanupSourceRemoved, item)
	case TransferActionRemoveTarget:
		return (tr.State == TransferCleaning || tr.State == TransferCancelling) && !item.TargetRemoved &&
			CanMarkCleanup(CleanupTargetRemoved, item)
	}
	return false
}
