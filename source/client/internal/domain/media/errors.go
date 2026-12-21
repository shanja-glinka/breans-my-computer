package media

import (
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// Sentinel errors describe business outcomes of the media slice. Adapters
// translate technical failures into these values at their boundary;
// callers compare with [errors.Is].
var (
	// ErrNotFound reports that the file does not exist, that the actor may
	// not see it, that the requested variant is not stored for it or that an
	// attachment id does not name an unattached file of the author. The
	// cases are deliberately indistinguishable so that private files are not
	// revealed to outsiders.
	ErrNotFound = errors.New("media not found")

	// ErrTooLarge reports that the file exceeds the configured size limit or
	// that an image has more pixels than the server processes.
	ErrTooLarge = errors.New("file is too large")

	// ErrUnsupportedType reports that the content is not in the allowed
	// list, or that a file sniffed as an image cannot be decoded as one.
	ErrUnsupportedType = errors.New("file type is not supported")

	// ErrAttached reports that the file is attached to a message or profile
	// and therefore cannot be deleted, or attached again, on its own.
	ErrAttached = errors.New("media is attached")

	// ErrUploadClaimLost reports that an upload no longer owns its live intent.
	// It must not publish ready metadata or remove another attempt's objects.
	ErrUploadClaimLost = errors.New("media upload claim lost")
)

// newValidationError builds the shared domain [user.ValidationError] so
// that the transport maps media validation to the same 400 response as
// user validation. The type is owned by package user; this package only
// reuses it.
func newValidationError(field, reason string) error {
	return &user.ValidationError{Field: field, Reason: reason}
}
