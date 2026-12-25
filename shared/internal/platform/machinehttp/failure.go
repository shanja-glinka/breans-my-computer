package machinehttp

import (
	"net/http"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// FailureRecorder is a response writer that keeps the cause of an internal answer, so the one log record of the request
// that fails names it. The HTTP middleware of the process implements it; [WriteError] finds it through Unwrap.
type FailureRecorder interface {
	// RecordFailure keeps the cause for the record of the failed request. Its text can quote a database or an address, so the
	// recorder chooses what of it the log may carry.
	RecordFailure(cause error)
}

// Internal returns cause as an internal answer that still carries it for the log. A translator that hides a cause from the
// caller uses it instead of a bare internal wire error, which would lose what failed.
func Internal(cause error) error { return &internalError{cause: cause} }

// internalError is a cause answered as internal.
type internalError struct{ cause error }

// Error implements error with the text of the cause.
func (e *internalError) Error() string { return e.cause.Error() }

// Unwrap puts the internal wire code first, so it wins over a code the cause itself carries.
func (e *internalError) Unwrap() []error {
	return []error{wire.NewError(wire.CodeInternal, ""), e.cause}
}

// recordFailure hands the cause of an internal answer to the recorder behind w.
func recordFailure(w http.ResponseWriter, err error) {
	if wrapped, ok := err.(*internalError); ok { //nolint:errorlint // only the outer wrapper of this package is dropped
		err = wrapped.cause
	}
	for w != nil {
		if recorder, ok := w.(FailureRecorder); ok {
			recorder.RecordFailure(err)
			return
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = wrapper.Unwrap()
	}
}
