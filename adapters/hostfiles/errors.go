package hostfiles

import (
	"errors"
	"fmt"
)

// Reason is the stable machine-readable cause of a refusal; later stages show it to an agent or a person.
type Reason string

// The refusal reasons. Their text is a contract: do not rename.
const (
	// ReasonRefusedName is a path component the export policy never lets out (a protected name, .git, a secret-looking name).
	ReasonRefusedName Reason = "refused_name"
	// ReasonSymlinkInPath is a symbolic link met in a source or destination path.
	ReasonSymlinkInPath Reason = "symlink_in_path"
	// ReasonNotRegularFile is an entry that is not a plain regular file with one link (or a component that is not a directory).
	ReasonNotRegularFile Reason = "not_regular_file"
	// ReasonTooLarge is a file larger than the limit given for it.
	ReasonTooLarge Reason = "too_large"
	// ReasonOutsideRoot is an absolute path, a ".." component or an empty path: a name that is not inside the pinned root.
	ReasonOutsideRoot Reason = "outside_root"
	// ReasonStoreFull is a store at its local byte limit with nothing the sweeper may evict.
	ReasonStoreFull Reason = "store_full"
	// ReasonIDConflict is a file id already stored with other bytes.
	ReasonIDConflict Reason = "id_conflict"
	// ReasonInvalidID is a file id that is not a canonical lowercase UUID.
	ReasonInvalidID Reason = "invalid_id"
	// ReasonUnsafeDestination is a session whose attachments entry is a symlink or not a directory.
	ReasonUnsafeDestination Reason = "unsafe_destination"
	// ReasonBudget is a copy that does not fit the per-turn budget (larger than the budget, or no room left without evicting).
	ReasonBudget Reason = "budget_exceeded"
	// ReasonSourceChanged is a source that changed while it was being captured.
	ReasonSourceChanged Reason = "source_changed"
	// ReasonNotFound is a source or a stored file that does not exist.
	ReasonNotFound Reason = "not_found"
	// ReasonUnsupported is a platform without the needed syscalls.
	ReasonUnsupported Reason = "unsupported_platform"
	// ReasonMaterializationTampered is a copy the host cannot vouch for: while it was written the agent moved or replaced
	// the temporary file or the attachments directory, so no path is reported for it.
	ReasonMaterializationTampered Reason = "materialization_tampered"
	// ReasonIOError is a technical failure (no descriptors left, an I/O error, no permission) that says nothing about the kind
	// of the file; it is never reported as a wrong file type. The system error is in Error.Internal.
	ReasonIOError Reason = "io_error"
	// ReasonStoreInUse is a store directory already owned by another Store, in this or another process.
	ReasonStoreInUse Reason = "store_in_use"
)

// Error is a refusal with a stable Reason and a human detail. errors.Is matches on the reason only.
type Error struct {
	// Reason is the stable cause.
	Reason Reason
	// Detail names what was refused: a component the agent itself named, an id, a count. It never carries a host path and
	// is safe to show to an agent.
	Detail string
	// Internal is for the host's logs only (an absolute path, a system error); it is not part of Error() and must not be
	// shown to an agent.
	Internal string
	// Needed is, for ReasonStoreFull, the number of bytes the refused file needed room for; 0 when it is not known.
	Needed int64
}

// Error implements error.
func (e *Error) Error() string {
	if e.Detail == "" {
		return "hostfiles: " + string(e.Reason)
	}
	return "hostfiles: " + string(e.Reason) + ": " + e.Detail
}

// Is reports whether target is a refusal with the same reason, so errors.Is(err, ErrTooLarge) works for any detail.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Reason == e.Reason
}

// Sentinels for errors.Is.
var (
	// ErrRefusedName matches ReasonRefusedName.
	ErrRefusedName = &Error{Reason: ReasonRefusedName}
	// ErrSymlinkInPath matches ReasonSymlinkInPath.
	ErrSymlinkInPath = &Error{Reason: ReasonSymlinkInPath}
	// ErrNotRegularFile matches ReasonNotRegularFile.
	ErrNotRegularFile = &Error{Reason: ReasonNotRegularFile}
	// ErrTooLarge matches ReasonTooLarge.
	ErrTooLarge = &Error{Reason: ReasonTooLarge}
	// ErrOutsideRoot matches ReasonOutsideRoot.
	ErrOutsideRoot = &Error{Reason: ReasonOutsideRoot}
	// ErrStoreFull matches ReasonStoreFull.
	ErrStoreFull = &Error{Reason: ReasonStoreFull}
	// ErrIDConflict matches ReasonIDConflict.
	ErrIDConflict = &Error{Reason: ReasonIDConflict}
	// ErrInvalidID matches ReasonInvalidID.
	ErrInvalidID = &Error{Reason: ReasonInvalidID}
	// ErrUnsafeDestination matches ReasonUnsafeDestination.
	ErrUnsafeDestination = &Error{Reason: ReasonUnsafeDestination}
	// ErrBudget matches ReasonBudget.
	ErrBudget = &Error{Reason: ReasonBudget}
	// ErrSourceChanged matches ReasonSourceChanged.
	ErrSourceChanged = &Error{Reason: ReasonSourceChanged}
	// ErrNotFound matches ReasonNotFound.
	ErrNotFound = &Error{Reason: ReasonNotFound}
	// ErrUnsupported matches ReasonUnsupported.
	ErrUnsupported = &Error{Reason: ReasonUnsupported}
	// ErrMaterializationTampered matches ReasonMaterializationTampered.
	ErrMaterializationTampered = &Error{Reason: ReasonMaterializationTampered}
	// ErrIOError matches ReasonIOError.
	ErrIOError = &Error{Reason: ReasonIOError}
	// ErrStoreInUse matches ReasonStoreInUse.
	ErrStoreInUse = &Error{Reason: ReasonStoreInUse}
)

// NeededBytes returns the room, in bytes, the store-full refusal inside err says the refused file needed, or fallback when err carries
// none: the caller frees that much before it tries again.
func NeededBytes(err error, fallback int64) int64 {
	if e, ok := errors.AsType[*Error](err); ok && e.Needed > 0 {
		return e.Needed
	}
	return fallback
}

// ReasonOf returns the refusal reason inside err, if any.
func ReasonOf(err error) (Reason, bool) {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Reason, true
	}
	return "", false
}

func refuse(reason Reason, format string, args ...any) error {
	return newRefusal(reason, format, args...)
}

func newRefusal(reason Reason, format string, args ...any) *Error {
	return &Error{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// ReasonCode returns the Reason as the word the host reports to Core when it cannot take a file (app/hostworker reads it through
// an interface and does not import this package).
func (e *Error) ReasonCode() string { return string(e.Reason) }
