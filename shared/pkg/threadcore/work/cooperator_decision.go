package work

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// maxDecisionRunes bounds each of the cooperator's engineering answers.
const maxDecisionRunes = 200

// CooperatorDecision records the engineering choices for a delegation that changes the project.
type CooperatorDecision struct {
	// Breaks names what the change could break.
	Breaks string `json:"breaks"`
	// Verify names how the change will be checked.
	Verify string `json:"verify"`
	// Simpler records whether a simpler solution is possible.
	Simpler string `json:"simpler"`
	// Undo explains how to revert the change.
	Undo string `json:"undo"`
	// Language names the language of the labels; empty takes the language the answers themselves are written in.
	Language string `json:"language,omitempty"`
}

// english reports whether the labels of the decision are in English: the named language, or answers without a Cyrillic letter.
func (d CooperatorDecision) english() bool {
	if primary, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(d.Language)), "-"); primary != "" {
		return primary == "en"
	}
	return !strings.ContainsFunc(d.Breaks+d.Verify+d.Simpler+d.Undo, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
}

// ComposeDecision checks the four engineering answers and formats them for the delegated goals.
func ComposeDecision(d CooperatorDecision) (string, error) {
	lines := []struct{ field, russian, english, value string }{
		{"breaks", "Что может сломаться", "What might break", d.Breaks},
		{"verify", "Что проверим", "What we will check", d.Verify},
		{"simpler", "Можно ли проще", "Can we do it more simply", d.Simpler},
		{"undo", "Как вернуть", "How to undo it", d.Undo},
	}
	english := d.english()
	var body strings.Builder
	if english {
		body.WriteString("Decided before starting")
	} else {
		body.WriteString("Решено до начала")
	}
	for _, line := range lines {
		value := strings.TrimSpace(line.value)
		if !utf8.ValidString(line.value) || value == "" || utf8.RuneCountInString(line.value) > maxDecisionRunes ||
			strings.ContainsAny(line.value, "\x00\r\n\v\f\u0085\u2028\u2029") {
			return "", fmt.Errorf("%w: decision.%s needs a single line of at most %d characters", ErrInvalid, line.field, maxDecisionRunes)
		}
		label := line.russian
		if english {
			label = line.english
		}
		fmt.Fprintf(&body, "\n- %s: %s", label, value)
	}
	return body.String(), nil
}

// DecisionDue reports whether these parts are the first delegation to a writing role on the cooperator's current task.
func (s State) DecisionDue(executionID string, parts []DelegatePart) bool {
	ai := s.attemptIndex(executionID)
	if !s.engineeringTurn(ai) || !slices.ContainsFunc(parts, s.partWrites) {
		return false
	}
	a := s.Attempts[ai]
	for _, it := range s.Items {
		if it.ParentID == a.ItemID && it.AuthorID == a.ParticipantID && it.internalPart() && it.RequestMessageID == "" &&
			s.partWrites(DelegatePart{Role: it.Role, TargetID: it.AddressedTo}) {
			return false
		}
	}
	return true
}

func (s State) engineeringTurn(ai int) bool {
	if !s.Work.Engineer || ai < 0 || s.disposition(ai) != threadcore.DispositionJudge {
		return false
	}
	a := s.Attempts[ai]
	it, ok := s.Item(a.ItemID)
	return ok && a.ParticipantID == s.cooperator() && it.kind() == ItemKindTask && it.ReviewOf == "" && it.FixOf == "" && it.ReportOf == ""
}

func (s State) partWrites(part DelegatePart) bool {
	for _, p := range s.Work.Participants {
		if p.kind() != ParticipantMember || (part.TargetID != "" && part.TargetID != p.ID) {
			continue
		}
		role := part.Role
		if role == "" && part.TargetID != "" {
			role = p.DefaultRole
		}
		if slices.Contains(p.Roles, role) &&
			slices.ContainsFunc(p.RoleGrants, func(g RoleGrant) bool { return g.Key == role && g.Workspace == "write" }) {
			return true
		}
	}
	return false
}

func (s State) applyDecision(ai int, parts []DelegatePart, decision *CooperatorDecision) error {
	if !s.engineeringTurn(ai) || !slices.ContainsFunc(parts, s.partWrites) {
		return nil
	}
	if decision == nil {
		if s.DecisionDue(s.Attempts[ai].ExecutionRequestID, parts) {
			return coded(ErrInvalid, CodeDecisionRequired, "%s", refusalHint(CodeDecisionRequired))
		}
		return nil
	}
	text, err := ComposeDecision(*decision)
	if err != nil {
		return err
	}
	for i := range parts {
		if !s.partWrites(parts[i]) {
			continue
		}
		parts[i].Goal += "\n\n" + text
		if len(parts[i].Goal) > MaxTextBytes {
			return fmt.Errorf("%w: a goal with the decision is longer than %d bytes", ErrInvalid, MaxTextBytes)
		}
	}
	return nil
}
