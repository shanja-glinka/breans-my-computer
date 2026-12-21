package conversation

import (
	"errors"
	"time"
)

// ErrPrivateLocked refuses content of a private conversation without a live unlock.
var ErrPrivateLocked = errors.New("private conversation locked")

// PrivateLocked reports whether the conversation's private content is locked for actor at now.
func (c Conversation) PrivateLocked(actor Actor, now time.Time) bool {
	return c.Private && actor.PrivateUntil <= now.Unix()
}
