package thread

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxDecisionLength and MaxDecisionSources bound a decision and its evidence.
const (
	MaxDecisionLength  = 1500
	MaxDecisionSources = 8
)

// ErrDecisionConflict means the decision changed before the command was applied.
var ErrDecisionConflict = errors.New("thread decision changed")

// Decision records a person's choice and the messages it rests on.
type Decision struct {
	Message          MessageView
	RecordedBy       string
	RecordedAt       time.Time
	SourceMessageIDs []string
	EndedAt          *time.Time
	EndReason        string
	EndedByName      string
}

// Active reports whether the choice still applies and its message is live.
func (d Decision) Active() bool {
	return d.EndedAt == nil && d.Message.DeletedAt == nil
}

// MayChange reports whether actor recorded the decision or authored the thread.
func (d Decision) MayChange(t Thread, actorID string) bool {
	return actorID != "" && (actorID == d.RecordedBy || actorID == t.AuthorID)
}

// DecisionDraft is a proposal attached to an agent reply with verified human sources.
type DecisionDraft struct {
	Text             string
	SourceMessageIDs []string
}

// CheckDecisionInput validates the part of recording a choice independent of storage.
func CheckDecisionInput(text string, sourceIDs []string) error {
	n := utf8.RuneCountInString(strings.TrimSpace(text))
	if n < 1 || n > MaxDecisionLength {
		return newValidationError("text", "must be 1 to 1500 characters")
	}
	if len(sourceIDs) > MaxDecisionSources {
		return InvalidDecisionSources()
	}
	return nil
}

// InvalidDecisionSources reports malformed or unavailable human sources.
func InvalidDecisionSources() error {
	return newValidationError("sourceMessageIds", "use up to 8 distinct live messages from people in this thread")
}

// DecisionWrite describes the stored changes a successful command may announce.
type DecisionWrite struct {
	Thread   Thread
	Message  Message
	Ended    *Message
	Replayed bool
}
