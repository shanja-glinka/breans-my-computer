package work

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const (
	// UnderstandingIDPrefix reserves the journal identities of the representative's first delegation notes.
	UnderstandingIDPrefix = "understood-"
	// MaxUnderstandingSummaryRunes bounds the summary of the assignment in characters.
	MaxUnderstandingSummaryRunes = 400
	// MaxUnderstandingConditions bounds the number of completion conditions.
	MaxUnderstandingConditions = 5
	// MaxUnderstandingBytes bounds the published Markdown of the first delegation.
	MaxUnderstandingBytes               = 8 << 10
	maxPublishedUnderstandingConditions = MaxUnderstandingConditions + maxAppliedProjectConditions
	// MaxUnderstandingConditionRunes bounds one completion condition in characters.
	MaxUnderstandingConditionRunes = 200
	// MaxUnderstandingDecidedRunes bounds the representative's own decisions in characters.
	MaxUnderstandingDecidedRunes = 400
	// MaxOwnerResultBytes bounds a result the representative sends to the owner from the inbox.
	MaxOwnerResultBytes = 4096
	// CodeOwnerMessageRouted identifies an owner message that will receive its own assignment.
	CodeOwnerMessageRouted = "owner_message_routed"
	// CodeAlreadyTold identifies a verbatim repeat of words already sent to the owner.
	CodeAlreadyTold = "already_told"
)

// Understanding describes how the representative understands the assignment before delegating it.
type Understanding struct {
	Summary     string   `json:"summary"`
	DoneWhen    []string `json:"doneWhen"`
	Decided     string   `json:"decided,omitempty"`
	FromProject []string `json:"fromProject,omitempty"`
	NotHere     []string `json:"notHere,omitempty"`
	Keep        []int    `json:"keep,omitempty"`
}

// ComposeUnderstanding validates the fields and formats the first delegation note as Markdown.
func ComposeUnderstanding(u Understanding) (string, error) {
	return composeUnderstanding(u, nil)
}

func composeUnderstanding(u Understanding, applied []ProjectCondition) (string, error) {
	summary, err := understandingLine(u.Summary, "summary", MaxUnderstandingSummaryRunes, true)
	if err != nil {
		return "", err
	}
	if len(u.DoneWhen)+len(applied) == 0 || len(u.DoneWhen) > MaxUnderstandingConditions || len(applied) > maxAppliedProjectConditions {
		return "", fmt.Errorf("%w: understanding needs 1 to %d completion conditions", ErrInvalid, MaxUnderstandingConditions)
	}
	decided, err := understandingLine(u.Decided, "decided", MaxUnderstandingDecidedRunes, false)
	if err != nil {
		return "", err
	}
	var body strings.Builder
	fmt.Fprintf(&body, "## Понимаю так\n\n%s\n\n## Готово, когда\n", summary)
	for i, condition := range u.DoneWhen {
		line, err := understandingLine(condition, "doneWhen", MaxUnderstandingConditionRunes, true)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&body, "\n%d. %s", i+1, line)
	}
	for i, condition := range applied {
		fmt.Fprintf(&body, "\n%d. %s", len(u.DoneWhen)+i+1, condition.Text)
	}
	if decided != "" {
		fmt.Fprintf(&body, "\n\n## Остальное решаю так\n\n%s", decided)
	}
	if body.Len() > MaxUnderstandingBytes {
		return "", fmt.Errorf("%w: understanding is longer than %d bytes", ErrInvalid, MaxUnderstandingBytes)
	}
	return body.String(), nil
}

func understandingLine(value, field string, maxRunes int, required bool) (string, error) {
	line := strings.TrimSpace(value)
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > maxRunes ||
		strings.ContainsAny(value, "\x00\r\n\v\f\u0085\u2028\u2029") ||
		(line == "" && required) || (line != "" && strings.ContainsRune("#>-*+|`", rune(line[0]))) {
		return "", fmt.Errorf("%w: understanding %s must be a plain single line of at most %d characters", ErrInvalid, field, maxRunes)
	}
	return line, nil
}

func understandingID(itemID string) string {
	digest := sha256.Sum256([]byte(itemID))
	return fmt.Sprintf("%s%x", UnderstandingIDPrefix, digest[:16])
}

// UnderstandingDue reports whether a first delegation from this attempt would send a note to the owner.
func (s State) UnderstandingDue(executionID string) bool {
	ai := s.attemptIndex(executionID)
	if s.Work.OwnerID == "" || s.Work.LocalOnly || !s.isCurrentRepresentativeAttempt(ai) {
		return false
	}
	item, ok := s.Item(s.Attempts[ai].ItemID)
	return ok && s.understandingDueFor(item)
}

func (s State) understandingDueFor(item Item) bool {
	return s.Work.OwnerID != "" && !s.Work.LocalOnly && item.AssigneeID == s.Work.RepresentativeID &&
		isHumanRoot(item) && item.ReportOf == "" && len(item.DependsOn) == 0 &&
		!s.IsScheduledOwnerInput(item.ID, item.SourceMessageID) && s.peerIndex(understandingID(item.ID)) < 0
}

// AudienceDue reports whether a submit from this attempt needs the representative to choose its audience.
func (s State) AudienceDue(executionID string) bool {
	return s.audienceDue(s.attemptIndex(executionID))
}

func (s State) audienceDue(ai int) bool {
	if !s.isCurrentRepresentativeAttempt(ai) {
		return false
	}
	item, ok := s.Item(s.Attempts[ai].ItemID)
	return ok && item.kind() == ItemKindInbox
}

func (s State) isCurrentRepresentativeAttempt(ai int) bool {
	return ai >= 0 && !s.Stopped() && s.Work.RepresentativeID != "" &&
		s.Attempts[ai].ParticipantID == s.Work.RepresentativeID && s.disposition(ai) == threadcore.DispositionJudge
}

func (s State) checkOwnerResult(ai int, cmd RecordResultInput) error {
	if !s.audienceDue(ai) || s.Work.OwnerID == "" {
		return fmt.Errorf("%w: only the current representative on an inbox assignment can submit with audience=owner", ErrForbidden)
	}
	if cmd.ServiceAction != "" || strings.TrimSpace(cmd.Text) == "" || len(cmd.Text) > MaxOwnerResultBytes ||
		!utf8.ValidString(cmd.Text) || strings.ContainsRune(cmd.Text, 0) {
		return fmt.Errorf("%w: audience=owner requires a result of at most %d bytes", ErrInvalid, MaxOwnerResultBytes)
	}
	if len(s.leftFollowups(ai)) > 0 {
		return coded(ErrInvalidTransition, CodeOwnerMessageRouted, "the owner's words will become your assignment; answer there and submit this turn with audience=team")
	}
	if s.alreadyToldOwner(cmd.Text) {
		return coded(ErrConflict, CodeAlreadyTold, "the owner already received these words; submit with audience=team")
	}
	return nil
}

func (s State) alreadyToldOwner(text string) bool {
	for _, att := range s.Attempts {
		r := att.Result
		if r == nil || r.Text != text || r.ServiceAction != "" {
			continue
		}
		if item, ok := s.Item(att.ItemID); ok &&
			(r.ToPerson && item.kind() == ItemKindInbox || r.SubmittedBy == s.Work.RepresentativeID && isAnswerRoot(item)) {
			return true
		}
	}
	for _, message := range s.PeerMessages {
		if message.From == s.Work.RepresentativeID && message.To == s.Work.OwnerID && message.Text == text && message.ServiceAction == "" &&
			(strings.HasPrefix(message.ID, OwnerProgressIDPrefix) || strings.HasPrefix(message.ID, UnderstandingIDPrefix)) {
			return true
		}
	}
	return false
}
