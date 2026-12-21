package conversation

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/mention"
)

// PersonalKey is the unique key of the personal conversation of two
// people, or of a person with an agent; order of the people is irrelevant.
func PersonalKey(personID string, otherKind MemberKind, otherID string) string {
	if otherKind == MemberAgent {
		return "h:" + personID + "|a:" + otherID
	}
	low, high := personID, otherID
	if high < low {
		low, high = high, low
	}
	return "h:" + low + "|h:" + high
}

// ValidateClientRequestID checks the idempotency key of a command.
func ValidateClientRequestID(id string) error {
	if strings.TrimSpace(id) == "" || len(id) > MaxClientRequestLen {
		return Invalid("clientRequestId is required and at most 128 bytes")
	}
	return nil
}

// NormalizeTitle trims and validates a group title.
func NormalizeTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > MaxTitleRunes {
		return "", Invalid("title must be 1..120 characters")
	}
	return title, nil
}

// ValidateText checks a message body; empty text needs attachments.
func ValidateText(text string, attachments int) error {
	if !utf8.ValidString(text) {
		return Invalid("text must be valid UTF-8")
	}
	if strings.TrimSpace(text) == "" && attachments == 0 {
		return Invalid("text or attachments are required")
	}
	if utf8.RuneCountInString(text) > MaxTextRunes {
		return Invalid("text is too long")
	}
	if attachments > MaxAttachments {
		return Invalid("too many attachments")
	}
	return nil
}

// PayloadDigest is sha256 over text, reply target and sorted attachment
// ids; the same client request id with another digest is a conflict.
func PayloadDigest(text, replyToID string, attachmentIDs []string) []byte {
	ids := slices.Clone(attachmentIDs)
	slices.Sort(ids)
	h := sha256.New()
	for _, part := range append([]string{text, replyToID}, ids...) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(part))
	}
	return h.Sum(nil)
}

// BodyDigest is sha256 of a message body kept after redaction.
func BodyDigest(body string) []byte {
	sum := sha256.Sum256([]byte(body))
	return sum[:]
}

// CanRead is the single read rule: the viewer is an ACTIVE member and not
// banned. The whole history is visible to every current member (D-72). A
// foreign conversation is reported as not found.
func CanRead(member *Member, banned bool) error {
	if member == nil || !member.Active() || member.Kind != MemberHuman || banned {
		return ErrNotFound
	}
	return nil
}

// RequireOwner allows owner-only commands.
func RequireOwner(c Conversation, actorID string) error {
	if c.OwnerID != actorID {
		return ErrNotOwner
	}
	return nil
}

// Target is one agent addressed by a message.
type Target struct {
	AgentID     string
	DisplayName string
	Trigger     TaskTrigger
	// PersonalRoleBindingGeneration freezes the addressed personal agent's active binding.
	PersonalRoleBindingGeneration int64
}

// Addressing is the deterministic result of D-72 addressing.
type Addressing struct {
	Mentions []Mention
	Targets  []Target
}

// Addressees resolves who must act on a human message (D-72): in a group,
// ACTIVE agent members named by @name plus the agent author of the replied
// message; in a personal human-agent conversation, that agent. There is no
// default addressee and no guessing. Duplicates collapse; mention order is
// kept. Messages of agents and system messages address nobody (MSG-07).
func Addressees(kind Kind, author MemberKind, text string, members []Member, replyTo *Message) Addressing {
	var out Addressing
	if author != MemberHuman {
		return out
	}
	agents := make([]Member, 0, len(members))
	for _, m := range members {
		if m.Kind == MemberAgent && m.Active() {
			agents = append(agents, m)
		}
	}
	seen := map[string]bool{}
	if kind == KindPersonal {
		for _, a := range agents {
			target := Target{AgentID: a.MemberID, DisplayName: a.AgentDisplayName, Trigger: TriggerPersonal}
			if a.PersonalRoleBinding != nil {
				target.PersonalRoleBindingGeneration = a.PersonalRoleGeneration
			}
			out.Targets = append(out.Targets, target)
			seen[a.MemberID] = true
		}
	}
	mentioned := map[string]bool{}
	for _, m := range mentionsIn(text, agents) {
		if len(out.Mentions) >= MaxMentions {
			break
		}
		if mentioned[m.agent.MemberID] {
			continue
		}
		mentioned[m.agent.MemberID] = true
		out.Mentions = append(out.Mentions, m.Mention)
		if !seen[m.agent.MemberID] {
			seen[m.agent.MemberID] = true
			out.Targets = append(out.Targets, Target{AgentID: m.agent.MemberID, DisplayName: m.agent.AgentDisplayName, Trigger: TriggerMention})
		}
	}
	slices.SortStableFunc(out.Mentions, func(x, y Mention) int { return x.Start - y.Start })
	if replyTo != nil && replyTo.AuthorKind == MemberAgent && !seen[replyTo.AuthorID] {
		for _, a := range agents {
			if a.MemberID == replyTo.AuthorID {
				out.Targets = append(out.Targets, Target{AgentID: a.MemberID, DisplayName: a.AgentDisplayName, Trigger: TriggerReply})
				break
			}
		}
	}
	return out
}

type found struct {
	Mention
	agent Member
}

// mentionsIn scans every "@" of text in order. At each position the longest
// agent name that forms a whole mention (boundary rule of [mention.Mentions])
// wins; a name shared by several agents is ambiguous and addresses nobody
// (D-72: no guessing). Offsets are UTF-16 code units of the original text.
func mentionsIn(text string, agents []Member) []found {
	var out []found
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		var best []Member
		bestLen := 0
		for _, a := range agents {
			n := len(a.AgentName)
			if n == 0 || i+1+n > len(text) || !strings.EqualFold(text[i+1:i+1+n], a.AgentName) {
				continue
			}
			end := i + 1 + n
			if end < len(text) {
				_, size := utf8.DecodeRuneInString(text[end:])
				end += size
			}
			if !mention.Mentions(text[i:end], a.AgentName) {
				continue
			}
			switch {
			case n > bestLen:
				best, bestLen = []Member{a}, n
			case n == bestLen:
				best = append(best, a)
			}
		}
		if len(best) != 1 {
			continue
		}
		f := found{agent: best[0]}
		f.AgentID, f.Start, f.Length = best[0].MemberID, UTF16Len(text[:i]), UTF16Len(text[i:i+1+bestLen])
		out = append(out, f)
		i += bestLen
	}
	return out
}
