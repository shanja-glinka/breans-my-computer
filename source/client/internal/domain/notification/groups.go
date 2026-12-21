package notification

import (
	"crypto/md5" //nolint:gosec // K25 uses MD5 as a deterministic key, not a security primitive.
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// GroupID derives the K25 key from the recipient and thread, or from the
// recipient and event for a notice without a thread. It matches SQL md5::uuid.
func GroupID(userID uuid.UUID, threadID *uuid.UUID, notificationID uuid.UUID) uuid.UUID {
	subject := notificationID
	if threadID != nil {
		subject = *threadID
	}
	sum := md5.Sum([]byte(userID.String() + ":" + subject.String())) //nolint:gosec // Identity only; matches the migration.
	return uuid.UUID(sum)
}

// Watermark identifies a group prefix in one database epoch.
type Watermark struct {
	Epoch string
	Seq   int64
}

// String encodes the opaque epoch.seq token used by browser and realtime APIs.
func (w Watermark) String() string { return w.Epoch + "." + strconv.FormatInt(w.Seq, 10) }

// ParseWatermark rejects malformed tokens as stale; callers must fetch a fresh group.
func ParseWatermark(token string) (Watermark, error) {
	epoch, seq, ok := strings.Cut(token, ".")
	raw, err := hex.DecodeString(epoch)
	if !ok || err != nil || len(raw) != 16 || epoch != strings.ToLower(epoch) {
		return Watermark{}, ErrStaleWatermark
	}
	n, err := strconv.ParseInt(seq, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != seq {
		return Watermark{}, ErrStaleWatermark
	}
	return Watermark{Epoch: epoch, Seq: n}, nil
}

// Stored reports whether a delivery inserted an event, with authoritative keys.
// GroupSeq is an epoch.seq token; duplicates return Inserted false and no token.
type Stored struct {
	NotificationID, GroupID, GroupSeq string
	Inserted                          bool
}

// GroupRead names the prefix observed by a caller.
type GroupRead struct{ ID, Watermark string }

// Counts counts cards for each view, independently of the number of events.
type Counts struct{ All, Unread, Replies int }

// ReadResult describes one committed read command for post-commit sync delivery.
type ReadResult struct {
	Reads    []GroupRead
	ReadIDs  []string
	GroupIDs []string
	Counts   Counts
	// UnreadEvents preserves the legacy event counter in the same commit receipt.
	UnreadEvents int
}

// Filter selects a group's ordering and relevant activity.
type Filter string

const (
	// All includes every group, ordered by its latest activity.
	All Filter = "ALL"
	// Unread includes only groups with unread events.
	Unread Filter = "UNREAD"
	// Replies includes groups with a direct reply, including read groups.
	Replies Filter = "REPLIES"
)

// GroupPosition binds a keyset position to one recipient/filter list revision.
// The app must encode all fields in its opaque, filter-scoped cursor.
type GroupPosition struct {
	At           time.Time
	ID, Revision string
}

// GroupQuery selects a keyset page. The app owns cursor encoding and limits.
// ErrStaleCursor requires replacing loaded pages by a fresh first-page query.
type GroupQuery struct {
	UserID string
	Filter Filter
	After  *GroupPosition
	Limit  int
}

// Actor is a public author reference; identity details are resolved in batches.
type Actor struct{ Kind, ID string }

// Target identifies canonical readable content to show before marking a group.
type Target struct {
	Thread       ThreadRef
	MessageID    string
	RevealBranch bool
}

// Group is a current card. Its Watermark is independent of displayed time.
type Group struct {
	ID, Source, Title, Watermark string
	// PageRevision binds this card position to its page snapshot.
	PageRevision            string
	Thread                  *ThreadRef
	ActivityAt, LastEventAt time.Time
	UnreadCount             int
	Lead                    Item
	Actors                  []Actor
	ActorOverflow           int
	Target                  *Target
}

// GroupPage is a bounded page with an independent continuation sentinel.
// RemainingCount is the exact number older than its tail, or nil when the
// optional count failed; failure never discards the already projected cards.
type GroupPage struct {
	Groups         []Group
	HasNextPage    bool
	RemainingCount *int
}
