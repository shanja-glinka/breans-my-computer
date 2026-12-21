package conversation

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The memory of a personal conversation with an agent (D-157): the owner's decisions, preferences and corrections the agent
// recorded, kept beyond the window of the last messages.
const (
	// MaxMemoryEntries bounds the active entries of one conversation.
	MaxMemoryEntries = 40
	// MaxMemoryEntryBytes bounds the text of one entry.
	MaxMemoryEntryBytes = 400
	// MaxMemoryBytes bounds the text of all active entries together.
	MaxMemoryBytes = 6 << 10
	// MaxMemoryTombstones bounds the deleted entries the owner's list still shows (newest first, without text).
	MaxMemoryTombstones = 40
	// MaxMemoryOps bounds the operations one result may carry; the rest are refused.
	MaxMemoryOps = 8
)

// MemoryState is the lifecycle of one entry.
type MemoryState string

// Memory states.
const (
	MemoryActive  MemoryState = "active"
	MemoryDeleted MemoryState = "deleted"
)

// Who deleted an entry.
const (
	MemoryDeletedByAgent = "agent"
	MemoryDeletedByOwner = "owner"
)

// MemoryKind says what an entry rests on (D-158 п. 4): an owner's decision rests on a message of the owner; a run checkpoint is the
// read boundary a scheduled run recorded and rests on that run's own system row, never on a message of a person.
type MemoryKind string

// Memory kinds. An empty kind is a decision, so entries written before kinds existed keep their meaning.
const (
	MemoryKindDecision   MemoryKind = "decision"
	MemoryKindCheckpoint MemoryKind = "checkpoint"
)

// OrDecision names an empty kind a decision.
func (k MemoryKind) OrDecision() MemoryKind {
	if k == "" {
		return MemoryKindDecision
	}
	return k
}

// MemoryEntry is one remembered decision, preference or correction of the owner. A deleted entry keeps no text.
type MemoryEntry struct {
	ID, ConversationID, AgentID string
	Text                        string
	// SourceMessageID is the message of the owner the entry rests on.
	SourceMessageID string
	State           MemoryState
	// Kind is decision or checkpoint; empty is a decision.
	Kind                 MemoryKind
	DeletedBy            string
	CreatedAt, UpdatedAt time.Time
}

// Memory operations an agent result may carry.
const (
	MemoryOpAdd    = "add"
	MemoryOpRevise = "revise"
	MemoryOpDelete = "delete"
)

// MemoryOp is one operation of the "memory" list of an agent result. Fields a kind does not use are empty (the strict
// schema sends them as null). The agent names the message an entry rests on by the position the context shows in brackets
// (it never sees message ids); the server resolves it. An add and a revise both need a source.
type MemoryOp struct {
	Op             string `json:"op"`
	ID             string `json:"id"`
	Text           string `json:"text"`
	SourcePosition int64  `json:"sourcePosition"`
	// Malformed marks an element of the list that could not be read as an operation; it is refused on its own, in order.
	Malformed bool `json:"-"`
}

// KnownMemoryOp returns op when it is one of the three kinds and "" otherwise, so a refusal never keeps a string the model chose.
func KnownMemoryOp(op string) string {
	switch op {
	case MemoryOpAdd, MemoryOpRevise, MemoryOpDelete:
		return op
	}
	return ""
}

// Reasons an operation is refused; the owner sees them next to the answer.
const (
	MemoryRefusedUnavailable = "memory_unavailable"
	MemoryRefusedInvalid     = "memory_invalid"
	MemoryRefusedErased      = "memory_erased"
	MemoryRefusedUnknownOp   = "unknown_operation"
	MemoryRefusedTooManyOps  = "too_many_operations"
	MemoryRefusedTextEmpty   = "text_empty"
	MemoryRefusedTextLong    = "text_too_long"
	MemoryRefusedTextInvalid = "text_invalid"
	MemoryRefusedSource      = "source_not_owner_message"
	// MemoryRefusedCheckpointOnly refuses what a scheduled run may not do: it records its read boundary as a checkpoint of its own
	// row and changes or deletes nothing else (D-158 п. 4).
	MemoryRefusedCheckpointOnly = "checkpoint_only"
	MemoryRefusedNotFound       = "entry_not_found"
	MemoryRefusedTooMany        = "too_many_entries"
	MemoryRefusedTooLarge       = "memory_too_large"
)

// MemoryChange is the outcome of one operation: applied, or refused with a reason.
type MemoryChange struct {
	Op      string `json:"op"`
	EntryID string `json:"entryId,omitempty"`
	Text    string `json:"text,omitempty"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
	// CallID names the record_memory call of a main session that made the change (D-163 п. 1), so a repeated call is answered
	// with it instead of applying again; empty for a change of a chat result.
	CallID string `json:"callId,omitempty"`
}

// CleanMemoryText trims the text of an entry and reports the refusal reason, "" when it is acceptable: one to
// [MaxMemoryEntryBytes] bytes of valid UTF-8 without control characters and without line or paragraph separators (U+2028, U+2029;
// an entry is a line, never a heading or a prompt block).
func CleanMemoryText(s string) (clean, reason string) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", MemoryRefusedTextEmpty
	case !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
	}):
		return "", MemoryRefusedTextInvalid
	case len(s) > MaxMemoryEntryBytes:
		return "", MemoryRefusedTextLong
	}
	return s, ""
}

// MemoryPlan is the result of [PlanMemory]: the rows to insert and to save, and one change per operation in order.
type MemoryPlan struct {
	Inserts, Updates []MemoryEntry
	Changes          []MemoryChange
}

// PlanMemory applies the operations of one result, each on its own, to the active entries of the conversation: a refused
// operation never stops the others and is never dropped. ownerMessage resolves a position of the context of the task to the id
// of an active message of the owner, false when it is none; newID issues the id of an added entry.
func PlanMemory(active []MemoryEntry, ops []MemoryOp, ownerMessage func(position int64) (string, bool), newID func() (string, error), conversationID, agentID string, now time.Time) (MemoryPlan, error) {
	var plan MemoryPlan
	byID := make(map[string]int, len(active)) // index into live
	live := make([]MemoryEntry, 0, len(active)+len(ops))
	total, count := 0, 0
	for _, e := range active {
		byID[e.ID] = len(live)
		live = append(live, e)
		total += len(e.Text)
		count++
	}
	touched := map[string]bool{}
	for i, op := range ops {
		// A refusal keeps no string the model chose: the kind is one of the three, the id only a real id of this pair.
		change := MemoryChange{Op: KnownMemoryOp(op.Op)}
		if _, known := byID[op.ID]; known {
			change.EntryID = op.ID
		}
		refuse := func(reason string) {
			change.Reason = reason
			plan.Changes = append(plan.Changes, change)
		}
		if i >= MaxMemoryOps {
			refuse(MemoryRefusedTooManyOps)
			continue
		}
		if op.Malformed {
			refuse(MemoryRefusedInvalid)
			continue
		}
		switch op.Op {
		case MemoryOpAdd, MemoryOpRevise:
			text, reason := CleanMemoryText(op.Text)
			if reason != "" {
				refuse(reason)
				continue
			}
			// A changed entry rests on a message of the owner just like a new one, and keeps that message as its source.
			source, ok := ownerMessage(op.SourcePosition)
			if !ok || source == "" {
				refuse(MemoryRefusedSource)
				continue
			}
			if op.Op == MemoryOpAdd {
				// An add of what an active entry of the pair already holds — the same text resting on the same message — is that
				// entry, not a second one (review F25(б)): a record_memory call repeated after a lost answer may reach the origin under
				// a new call name, and its add must not write twice. The change names the existing entry.
				if same := slices.IndexFunc(live, func(e MemoryEntry) bool {
					return e.State == MemoryActive && e.Text == text && e.SourceMessageID == source
				}); same >= 0 {
					change.EntryID, change.Text, change.Applied = live[same].ID, text, true
					plan.Changes = append(plan.Changes, change)
					continue
				}
				if count >= MaxMemoryEntries {
					refuse(MemoryRefusedTooMany)
					continue
				}
				if total+len(text) > MaxMemoryBytes {
					refuse(MemoryRefusedTooLarge)
					continue
				}
				id, err := newID()
				if err != nil {
					return MemoryPlan{}, err
				}
				byID[id] = len(live)
				live = append(live, MemoryEntry{ID: id, ConversationID: conversationID, AgentID: agentID, Text: text, SourceMessageID: source, State: MemoryActive, CreatedAt: now, UpdatedAt: now})
				touched[id] = true
				total += len(text)
				count++
				change.EntryID, change.Text = id, text
				change.Applied = true
				plan.Changes = append(plan.Changes, change)
				continue
			}
			at, ok := byID[op.ID]
			if !ok || live[at].State != MemoryActive {
				refuse(MemoryRefusedNotFound)
				continue
			}
			if total-len(live[at].Text)+len(text) > MaxMemoryBytes {
				refuse(MemoryRefusedTooLarge)
				continue
			}
			total += len(text) - len(live[at].Text)
			live[at].Text, live[at].SourceMessageID, live[at].UpdatedAt = text, source, now
			touched[op.ID] = true
			change.Text = text
			change.Applied = true
			plan.Changes = append(plan.Changes, change)
		case MemoryOpDelete:
			at, ok := byID[op.ID]
			if !ok || live[at].State != MemoryActive {
				refuse(MemoryRefusedNotFound)
				continue
			}
			change.Text = live[at].Text
			total -= len(live[at].Text)
			count--
			live[at].Text, live[at].State, live[at].DeletedBy, live[at].UpdatedAt = "", MemoryDeleted, MemoryDeletedByAgent, now
			touched[op.ID] = true
			change.Applied = true
			plan.Changes = append(plan.Changes, change)
		default:
			refuse(MemoryRefusedUnknownOp)
		}
	}
	known := make(map[string]bool, len(active))
	for _, e := range active {
		known[e.ID] = true
	}
	for _, e := range live {
		switch {
		case !touched[e.ID]:
		case known[e.ID]:
			plan.Updates = append(plan.Updates, e)
		case e.State == MemoryActive: // added and still there; added and deleted in one result is never stored
			plan.Inserts = append(plan.Inserts, e)
		}
	}
	return plan, nil
}
