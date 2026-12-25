package notification

import (
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/event"
)

// MaxBodyLength is how many runes of the announced text a notification body
// carries (D-59); longer texts are cut by [Body].
const MaxBodyLength = 140

// Notification is one stored notice addressed to the person named by UserID.
// Kind classifies it for the client ([event.KindAccessApproved],
// [event.KindAccessBlocked], [event.KindThreadReply],
// [event.KindInfoPublication]). Title and Body are the
// stored snapshots. Readers project the current canonical message text instead
// of exposing stale or deleted message content.
// ThreadID and MessageID are "" for a notice that points at nothing. ReadAt is
// nil while the notice is unread.
type Notification struct {
	ID        string
	UserID    string
	Kind      event.NotificationKind
	Title     string
	Body      string
	ThreadID  string
	MessageID string
	CreatedAt time.Time
	ReadAt    *time.Time
	GroupID   string
	GroupSeq  string
	ActorKind string
	ActorID   string
	Addressed bool
}

// ThreadRef is the current identity of the thread a notification points at,
// read when the list is served rather than stored with the notice.
type ThreadRef struct {
	ID    string
	Title string
}

// Item is a stored notification together with the thread it points at.
// Thread is nil when the notice points at no thread or the thread is gone.
type Item struct {
	Notification

	Thread           *ThreadRef
	BodyDeleted      bool
	AttachmentCount  int
	BranchReplyCount int
	RootID           string
}

// Body returns the first [MaxBodyLength] runes of text, the opening a
// notification shows instead of the whole message.
func Body(text string) string {
	if utf8.RuneCountInString(text) <= MaxBodyLength {
		return text
	}
	return string([]rune(text)[:MaxBodyLength])
}
