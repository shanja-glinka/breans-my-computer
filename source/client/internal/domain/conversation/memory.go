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
	// MaxFollowUps bounds the active follow-ups inside the entries of a conversation (D-219 item 1).
	MaxFollowUps = 10
	// MaxFollowUpAhead bounds how far a follow-up window reaches.
	MaxFollowUpAhead = 60 * 24 * time.Hour
	// MaxFollowUpMoves bounds how often one follow-up is moved.
	MaxFollowUpMoves = 1
	// defaultFollowUpWindow closes a follow-up recorded without an explicit end.
	defaultFollowUpWindow = 7 * 24 * time.Hour
)

// Why a follow-up was closed by the service; an entry the owner or the agent deleted has no outcome.
const (
	FollowUpContacted     = "contacted"
	FollowUpQuiet         = "quiet"
	FollowUpExpired       = "expired"
	FollowUpSourceChanged = "source_changed"
)

// FollowUp is when the agent returns to the message an entry of kind follow_up rests on.
type FollowUp struct {
	NotBefore, NotAfter time.Time
	// SourceRevision is the revision of the owner's message the entry was recorded from: an edit ends the follow-up.
	SourceRevision int64
	Moves          int
	Outcome        string
	ClosedAt       *time.Time
}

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

// MemoryKind says what an entry rests on (D-158 item 4): an owner's decision rests on a message of the owner; a run checkpoint is the
// read boundary a scheduled run recorded and rests on that run's own system row, never on a message of a person.
type MemoryKind string

// Memory kinds. An empty kind is a decision, so entries written before kinds existed keep their meaning.
const (
	MemoryKindDecision   MemoryKind = "decision"
	MemoryKindCheckpoint MemoryKind = "checkpoint"
	MemoryKindFollowUp   MemoryKind = "follow_up"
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
	// FollowUp is set for the kind follow_up only.
	FollowUp *FollowUp
}

// Expired reports a follow-up whose window has passed: it is no longer in force and takes no room of the limits.
func (e MemoryEntry) Expired(now time.Time) bool {
	return e.Kind == MemoryKindFollowUp && e.FollowUp != nil && !e.FollowUp.NotAfter.IsZero() && !now.Before(e.FollowUp.NotAfter)
}

// ClosedByService reports a follow-up the service closed after its use or its term. Unlike a deletion, it withdraws no
// turn that was already given the entry.
func (e MemoryEntry) ClosedByService() bool {
	return e.Kind == MemoryKindFollowUp && e.FollowUp != nil && e.FollowUp.Outcome != "" && e.FollowUp.Outcome != FollowUpSourceChanged
}

// MemoryFollowUp is the window of an operation that records or moves a follow-up, both times in RFC 3339.
type MemoryFollowUp struct {
	NotBefore string `json:"notBefore"`
	NotAfter  string `json:"notAfter,omitempty"`
}

func (w MemoryFollowUp) window(now time.Time) (from, to time.Time, ok bool) {
	from, err := time.Parse(time.RFC3339, w.NotBefore)
	if err != nil || !from.After(now) {
		return from, to, false
	}
	latest := now.Add(MaxFollowUpAhead)
	if w.NotAfter == "" {
		to = from.Add(defaultFollowUpWindow)
		if to.After(latest) {
			to = latest
		}
	} else if to, err = time.Parse(time.RFC3339, w.NotAfter); err != nil || to.After(latest) {
		return from, to, false
	}
	// The order is checked on the stored precision: two times within one microsecond are one.
	from, to = from.UTC().Truncate(time.Microsecond), to.UTC().Truncate(time.Microsecond)
	return from, to, to.After(from)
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
	// FollowUp makes an added entry a follow-up, and moves the window of one on revise.
	FollowUp *MemoryFollowUp `json:"followUp,omitempty"`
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
	// row and changes or deletes nothing else (D-158 item 4).
	MemoryRefusedCheckpointOnly = "checkpoint_only"
	MemoryRefusedNotFound       = "entry_not_found"
	MemoryRefusedTooMany        = "too_many_entries"
	MemoryRefusedTooLarge       = "memory_too_large"
	MemoryRefusedFollowUps      = "too_many_follow_ups"
	MemoryRefusedFollowUpTime   = "follow_up_time"
	MemoryRefusedFollowUpMoved  = "follow_up_moved"
)

// MemoryChange is the outcome of one operation: applied, or refused with a reason.
type MemoryChange struct {
	Op      string `json:"op"`
	EntryID string `json:"entryId,omitempty"`
	Text    string `json:"text,omitempty"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
	// CallID names the record_memory call of a main session that made the change (D-163 item 1), so a repeated call is answered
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
	total, count, follows := 0, 0, 0
	for _, e := range active {
		if e.Expired(now) {
			continue
		}
		byID[e.ID] = len(live)
		live = append(live, e)
		total += len(e.Text)
		count++
		if e.Kind == MemoryKindFollowUp {
			follows++
		}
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
			at, held := byID[op.ID]
			// A move of a follow-up changes its window only: it keeps the text and the source it does not name.
			move := op.Op == MemoryOpRevise && op.FollowUp != nil && held && live[at].State == MemoryActive && live[at].Kind == MemoryKindFollowUp
			if op.FollowUp != nil && op.Op == MemoryOpRevise && !move {
				refuse(MemoryRefusedNotFound)
				continue
			}
			var from, to time.Time
			if op.FollowUp != nil {
				var ok bool
				if from, to, ok = op.FollowUp.window(now); !ok {
					refuse(MemoryRefusedFollowUpTime)
					continue
				}
			}
			if move && op.Text == "" {
				op.Text = live[at].Text
			}
			text, reason := CleanMemoryText(op.Text)
			if reason != "" {
				refuse(reason)
				continue
			}
			// A changed entry rests on a message of the owner just like a new one, and keeps that message as its source.
			source, ok := ownerMessage(op.SourcePosition)
			if move && op.SourcePosition == 0 {
				source, ok = live[at].SourceMessageID, true
			}
			if !ok || source == "" {
				refuse(MemoryRefusedSource)
				continue
			}
			if op.Op == MemoryOpAdd {
				// An add of what an active entry of the pair already holds — the same text resting on the same message, and the
				// same window when either is a follow-up — is that entry, not a second one (review F25(b)): a record_memory call repeated after a lost answer may reach the origin under
				// a new call name, and its add must not write twice. The change names the existing entry.
				if same := slices.IndexFunc(live, func(e MemoryEntry) bool {
					if e.State != MemoryActive || e.Text != text || e.SourceMessageID != source || (e.Kind == MemoryKindFollowUp) != (op.FollowUp != nil) {
						return false
					}
					return op.FollowUp == nil || e.FollowUp != nil && e.FollowUp.NotBefore.Equal(from) && e.FollowUp.NotAfter.Equal(to)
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
				if op.FollowUp != nil && follows >= MaxFollowUps {
					refuse(MemoryRefusedFollowUps)
					continue
				}
				id, err := newID()
				if err != nil {
					return MemoryPlan{}, err
				}
				byID[id] = len(live)
				entry := MemoryEntry{ID: id, ConversationID: conversationID, AgentID: agentID, Text: text, SourceMessageID: source, State: MemoryActive, CreatedAt: now, UpdatedAt: now}
				if op.FollowUp != nil {
					entry.Kind, entry.FollowUp = MemoryKindFollowUp, &FollowUp{NotBefore: from, NotAfter: to}
					follows++
				}
				live = append(live, entry)
				touched[id] = true
				total += len(text)
				count++
				change.EntryID, change.Text = id, text
				change.Applied = true
				plan.Changes = append(plan.Changes, change)
				continue
			}
			if !held || live[at].State != MemoryActive {
				refuse(MemoryRefusedNotFound)
				continue
			}
			if move && (live[at].FollowUp == nil || live[at].FollowUp.Moves >= MaxFollowUpMoves) {
				refuse(MemoryRefusedFollowUpMoved)
				continue
			}
			if total-len(live[at].Text)+len(text) > MaxMemoryBytes {
				refuse(MemoryRefusedTooLarge)
				continue
			}
			total += len(text) - len(live[at].Text)
			live[at].Text, live[at].SourceMessageID, live[at].UpdatedAt = text, source, now
			if move {
				next := *live[at].FollowUp
				next.NotBefore, next.NotAfter, next.Moves = from, to, next.Moves+1
				live[at].FollowUp = &next
			}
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
			if live[at].Kind == MemoryKindFollowUp {
				follows--
			}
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
