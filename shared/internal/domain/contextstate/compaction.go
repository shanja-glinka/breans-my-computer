package contextstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// Compaction states describe durable preparation and reconciliation; an unknown
// submit is never reset to prepared and never licenses another inference.
const (
	CompactionPrepared  = "prepared"
	CompactionSubmitted = "submitted"
	CompactionCompleted = "completed"
	CompactionBlocked   = "blocked"
)

// ErrPending leaves the parent queued before it holds any executor slot.
var ErrPending = errors.New("context compaction pending")

// ErrBlocked reports an explicit compaction failure without archive deletion.
var ErrBlocked = errors.New("context compaction blocked")

// Excerpt preserves the full exact public message and its original author kind. It cannot claim
// that an agent's hypothesis was a human choice or replace canonical evidence.
type Excerpt struct {
	SourceID   string `json:"sourceId"`
	AuthorKind string `json:"authorKind"`
	Quote      string `json:"quote"`
}

// Head exposes the current CAS ID even when its derived memory became stale.
// Checkpoint and Revision are both nil unless access and sources revalidate.
type Head struct {
	ID              string
	RequiredSources []Source
	Checkpoint      *Checkpoint
	Revision        *Revision
}

// Compaction is a durable service operation linked to an unsent parent turn.
// ParentRequest has no transient fetch capability. Shadow fixes the exact
// covered source prefix; the final parent revision is stored separately once.
type Compaction struct {
	ParentSubmitted                                                             bool
	ID, Key, ParentRunID, ParentQuotaKey, RootOperationID, RequesterID, PayerID string
	PredecessorID, State, Failure                                               string
	ParentFundingSnapshot                                                       json.RawMessage
	ChildFundingSnapshot                                                        json.RawMessage
	RequiredSources                                                             []Source
	ParentRequest                                                               json.RawMessage
	ChildRequest                                                                json.RawMessage
	ChildMaxOutputBytes                                                         int64
	ParentRevision                                                              Revision
	Shadow                                                                      Revision
	CreatedAt                                                                   time.Time
}

// Group is one indivisible source group. A message includes all file descriptors;
// a position remains one record. Future tool origins must supply complete call/
// result batches as one Group, rather than expose independent protocol halves.
type Group struct {
	Sources []Source        `json:"sources"`
	Data    json.RawMessage `json:"data"`
}

// TakeGroups chooses a nonempty bounded prefix without splitting any group.
// A single group that does not fit blocks rather than truncating its content.
func TakeGroups(groups []Group, maxBytes int64) ([]Group, error) {
	var used int64
	var out []Group
	for _, group := range groups {
		raw, err := json.Marshal(group)
		if err != nil {
			return nil, ErrInvalid
		}
		if int64(len(raw)) > maxBytes-used {
			if len(out) == 0 {
				return nil, ErrTooLarge
			}
			break
		}
		used += int64(len(raw))
		out = append(out, group)
	}
	return out, nil
}

// ValidateMemory checks protected human input, typed own-position anchors and
// exact provenance before a model candidate can become derived memory. Public
// excerpts retain the full exact message: arbitrary prose has no trustworthy
// condition segmentation. No free-form human-choice attribution exists.
func ValidateMemory(memory Memory, revision Revision) error {
	var input CanonicalInput
	if json.Unmarshal(revision.Canonical, &input) != nil {
		return ErrInvalid
	}
	if memory.Goal != ProtectedGoal(input.Request) {
		return ErrInvalid
	}
	human := map[string]string{}
	public := map[string]MessageData{}
	add := func(m MessageData) {
		if m.AuthorKind == "human" {
			human[m.ID] = m.Text
		} else if m.ID != "" && m.Text != "" {
			public[m.ID] = m
		}
	}
	add(input.Request)
	add(input.Trigger)
	if input.Through != nil {
		add(*input.Through)
	}
	for _, m := range input.History {
		add(m)
	}
	if input.ReplyTo != nil {
		add(*input.ReplyTo)
	}
	conditions := make([]string, 0, len(human))
	for _, text := range human {
		conditions = append(conditions, text)
	}
	if !sameStrings(memory.HumanConditions, conditions) {
		return ErrInvalid
	}
	var theses, assumptions, reconsider, unknowns []string
	for _, p := range input.OwnPositions {
		var position struct{ Thesis, Assumptions, RevisionConditions, Unknowns, Stance, StatementType string }
		if json.Unmarshal(p.Position, &position) != nil {
			return ErrInvalid
		}
		theses = append(theses, fmt.Sprintf("[%s; %s] %s", position.Stance, position.StatementType, position.Thesis))
		assumptions = append(assumptions, position.Assumptions)
		reconsider = append(reconsider, position.RevisionConditions)
		unknowns = append(unknowns, position.Unknowns)
	}
	if !sameStrings(memory.OwnTheses, theses) || !sameStrings(memory.Assumptions, assumptions) || !sameStrings(memory.RevisionConditions, reconsider) || !sameStrings(memory.OpenQuestions, unknowns) || len(memory.RejectedAlternatives) != 0 {
		return ErrInvalid
	}
	refs := make([]string, 0, len(revision.Sources))
	for _, s := range revision.Sources {
		refs = append(refs, s.ID)
	}
	if !sameStrings(memory.SourceIDs, refs) {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, excerpt := range memory.PublicExcerpts {
		m, ok := public[excerpt.SourceID]
		if !ok || seen[m.ID] || excerpt.AuthorKind != m.AuthorKind || excerpt.Quote != m.Text {
			return ErrInvalid
		}
		seen[m.ID] = true
	}
	if len(seen) != len(public) {
		return ErrInvalid
	}
	return nil
}

// ProtectedGoal preserves file-only human requests without inventing intent.
func ProtectedGoal(request MessageData) string {
	if request.Text != "" {
		return request.Text
	}
	files, _ := json.Marshal(request.Files)
	return "Attached request: " + string(files)
}

// ContainsSources checks complete exact coverage without reading derived text.
func ContainsSources(sources, required []Source) bool {
	seen := make(map[Source]bool, len(sources))
	for _, ref := range sources {
		seen[ref] = true
	}
	for _, ref := range required {
		if !seen[ref] {
			return false
		}
	}
	return true
}

func sameStrings(a, b []string) bool {
	a = slices.Clone(a)
	b = slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// ParseMemory accepts exactly one structured compaction result and rejects
// untyped human-choice fields or extra provider prose outside the schema.
func ParseMemory(raw []byte) (Memory, error) {
	var memory Memory
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&memory) != nil {
		return memory, ErrInvalid
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return memory, ErrInvalid
	}
	return memory, nil
}
