package thread

import (
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// Sentinel errors describe business outcomes of the discussion slice.
// Adapters translate technical failures into these values at their
// boundary; callers compare with [errors.Is].
var (
	ErrMessageVersion   = errors.New("message revision conflict")
	ErrMessageNotAuthor = errors.New("only the human message author may do this")
	ErrMessageDeleted   = errors.New("message is deleted")
	// ErrNotFound reports that the thread does not exist or that the actor
	// may not see it. The two cases are deliberately indistinguishable so that
	// private threads are not revealed to outsiders.
	ErrNotFound = errors.New("thread not found")

	// ErrResyncRequired reports that a thread change cursor cannot continue:
	// it is foreign or malformed, the thread's access epoch changed since it
	// was issued, or it lies behind the retained journal or ahead of its end.
	// The client drops the box and reads a fresh snapshot (IMPL-063, A-1).
	ErrResyncRequired = errors.New("resync required")

	// ErrClosed reports that a closed thread no longer accepts new messages.
	ErrClosed = errors.New("thread is closed")

	// ErrParentNotFound reports that the parent named by a reply does not
	// exist in the same thread.
	ErrParentNotFound = errors.New("parent message not found in thread")

	// ErrAudienceUnconfirmed reports that creating a public thread needs explicit confirmation.
	ErrAudienceUnconfirmed = errors.New("update the app to publish for everyone")

	// ErrNotAuthor reports that only the author of the thread (or, for the
	// agent composition, an administrator) may perform the operation.
	ErrNotAuthor = errors.New("only the thread author may do this")

	// ErrTitleNotFailed reports that naming may be retried only after it
	// failed: the thread is still pending or already named.
	ErrTitleNotFailed = errors.New("thread naming has not failed")

	// ErrNamingOverloaded reports that the ambient naming queue is full for
	// the service or for this user, so the caller should retry later.
	ErrNamingOverloaded = errors.New("thread naming is overloaded")

	// ErrQueryTooLong reports that a feed search substring exceeds
	// [MaxSearchQueryLength] runes after trimming; the transport answers 400
	// invalid_query.
	ErrQueryTooLong = errors.New("search query is too long")

	// ErrInfoReadOnly reports that an information thread (D-67) accepts no
	// message, management or agent change through the API: its content is
	// written only by migrations. The transport answers 409
	// info_thread_read_only.
	ErrInfoReadOnly = errors.New("information thread is read-only")

	// ErrSectionNotFound reports that the "About the product" section named
	// by the client does not exist.
	ErrSectionNotFound = errors.New("section not found")

	// ErrChannelNotFound reports that no information thread publishes to the
	// subscription channel named by the client.
	ErrChannelNotFound = errors.New("subscription channel not found")

	// ErrDuplicateRequest reports that a message with the same client request
	// id was already stored for this author and thread; the caller returns the
	// stored message instead of failing.
	ErrDuplicateRequest = errors.New("duplicate client request id")
)

// newValidationError builds the shared domain [user.ValidationError] so that
// the transport maps thread validation to the same 400 response as user
// validation. The type is owned by package user; this package only reuses it.
func newValidationError(field, reason string) error {
	return &user.ValidationError{Field: field, Reason: reason}
}
