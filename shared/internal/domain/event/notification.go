package event

import "time"

// NotificationKind classifies a notification so that clients can render it
// and route the person to the right place.
type NotificationKind string

// Notification kinds produced by the admission and discussion scenarios.
const (
	// KindAccessApproved tells a person that an administrator admitted them.
	KindAccessApproved NotificationKind = "access.approved"

	// KindAccessBlocked tells a person that an administrator blocked them.
	KindAccessBlocked NotificationKind = "access.blocked"

	// KindThreadReply tells a person that somebody else replied in a thread
	// they opened or took part in (D-59). ThreadID names where to go.
	KindThreadReply NotificationKind = "thread.reply"

	// KindInfoPublication tells a subscriber of a channel that an
	// information thread published a new message (D-68). ThreadID names the
	// publication.
	KindInfoPublication NotificationKind = "info.publication"

	// KindArchiveReady tells a person that the archive of their data can be downloaded (D-227 item 6).
	KindArchiveReady NotificationKind = "archive.ready"

	// KindArchiveFailed tells a person that the archive of their data did not come out.
	KindArchiveFailed NotificationKind = "archive.failed"
)

// Notification references one committed notice addressed to one person.
// Clients fetch its current content through GraphQL; realtime never carries
// a text snapshot. GroupSeq is the authoritative epoch.seq storage token.
// ThreadID and MessageID are empty for admission notices.
type Notification struct {
	ID        string
	GroupID   string
	GroupSeq  string
	MessageID string
	Kind      NotificationKind
	ThreadID  string
	CreatedAt time.Time
}

// NewNotificationEvent wraps a committed notice reference in a notification
// event. The legacy id alias is retained beside notificationId. Version stays
// 1 because the notice identity is immutable; GroupSeq orders its group.
func NewNotificationEvent(eventID string, n Notification) Event {
	payload := map[string]any{
		"id":             n.ID,
		"notificationId": n.ID,
		"groupId":        n.GroupID,
		"groupSeq":       n.GroupSeq,
		"kind":           string(n.Kind),
		"createdAt":      n.CreatedAt,
	}
	if n.ThreadID != "" {
		payload["threadId"] = n.ThreadID
	}
	if n.MessageID != "" {
		payload["messageId"] = n.MessageID
	}
	return Event{
		ID: eventID, Type: TypeNotification,
		Entity:  EntityRef{Kind: KindNotification, ID: n.ID},
		Version: 1, OccurredAt: n.CreatedAt, Payload: payload,
	}
}
