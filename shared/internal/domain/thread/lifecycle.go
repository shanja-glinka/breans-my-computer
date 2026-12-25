package thread

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// Status determines whether a readable discussion accepts new messages.
type Status string

// Discussion statuses. Deletion is a separate tombstone.
const (
	StatusOpen   Status = "open"
	StatusClosed Status = "closed"
)

// ParseStatus rejects values other than open and closed.
func ParseStatus(raw string) (Status, error) {
	switch s := Status(raw); s {
	case StatusOpen, StatusClosed:
		return s, nil
	default:
		return "", newValidationError("status", fmt.Sprintf("unknown value %q", raw))
	}
}

// AuthorizePosting rejects deleted threads, information threads, which
// accept no message through the API ([ErrInfoReadOnly], D-67), and closed
// discussions.
func (t Thread) AuthorizePosting() error {
	if t.DeletedAt != nil {
		return ErrNotFound
	}
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	if t.Status == StatusClosed {
		return ErrClosed
	}
	return nil
}

// ValidateManualTitle collapses whitespace and rejects empty or overlong input.
func ValidateManualTitle(raw string) (string, error) {
	title := strings.Join(strings.Fields(raw), " ")
	if title == "" {
		return "", newValidationError("title", "must not be empty")
	}
	if utf8.RuneCountInString(title) > MaxTitleLength {
		return "", newValidationError("title", fmt.Sprintf("must be at most %d characters", MaxTitleLength))
	}
	return title, nil
}

// AuthorizeManagement permits the author or admin to manage a readable
// discussion. An information thread is managed by nobody through the API
// ([ErrInfoReadOnly], D-67).
func (p Access) AuthorizeManagement(t Thread, actor user.User) error {
	if err := p.AuthorizeActor(actor); err != nil {
		return err
	}
	if t.DeletedAt != nil {
		return ErrNotFound
	}
	if t.IsInfo() {
		return ErrInfoReadOnly
	}
	return authorOrAdmin(t, actor)
}

// CanPost projects the posting policy for an already readable thread: an
// admitted person may reply unless the thread is closed, deleted or an
// information thread.
func (p Access) CanPost(t Thread, actor user.User) bool {
	return p.AuthorizeActor(actor) == nil && t.AuthorizePosting() == nil
}

// CanManage projects the management policy for an already readable thread.
func (p Access) CanManage(t Thread, actor user.User) bool {
	return p.AuthorizeManagement(t, actor) == nil
}
