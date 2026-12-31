package contextstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// Errors describe invalid input, changed sources and lost checkpoint CAS.
var (
	ErrInvalid  = errors.New("invalid canonical context")
	ErrStale    = errors.New("context sources or access changed")
	ErrConflict = errors.New("checkpoint predecessor changed")
	ErrNotFound = errors.New("context revision not found")
	ErrTooLarge = errors.New("mandatory context exceeds configured input bound")
)

// Scope separates every agent's memory and ACL generation.
type Scope struct {
	Domain          string `json:"domain"`
	ContainerID     string `json:"containerId"`
	AgentID         string `json:"agentId"`
	BehaviorVersion int    `json:"behaviorVersion"`
	VisibilityEpoch int64  `json:"visibilityEpoch"`
}

// Source binds one permitted canonical row and its exact revision/content.
type Source struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Digest   string `json:"digest"`
}

// InputEstimate separates measured serialization bytes from unknown tokens.
// A nil TokenEstimate never means zero tokens or an exact monetary ceiling.
type InputEstimate struct {
	SerializedBytes int64  `json:"serializedBytes"`
	TokenEstimate   *int64 `json:"tokenEstimate"`
	TokenMethod     string `json:"tokenMethod"`
	// Coverage explicitly excludes the provider-side expansion of fetched files.
	Coverage string `json:"coverage"`
}

// Revision is an immutable reconstruction input, with no native handles or digest
// summaries. Canonical holds the exact origin-owned inputs; Envelope is the serialized text/schema and file-descriptor input. Fetched
// attachment content and provider framing are not an exact counted token bound.
type Revision struct {
	ID          string `json:"id"`
	Scope       Scope  `json:"scope"`
	RequesterID string `json:"requesterId"`
	ExecutionID string `json:"executionId"`
	// ParentRunID binds a compaction-only shadow revision to its actual turn.
	// Empty means this is the final turn revision, whose ID is the run ID.
	ParentRunID string `json:"parentRunId,omitempty"`
	// CheckpointID names the installed derived prefix actually used by this turn.
	CheckpointID string          `json:"checkpointId,omitempty"`
	CycleID      string          `json:"cycleId"`
	CutoffID     string          `json:"cutoffId"`
	CutoffAt     time.Time       `json:"cutoffAt"`
	MaxRound     int             `json:"maxRound"`
	Sources      []Source        `json:"sources"`
	ToolScope    *ToolScope      `json:"toolScope,omitempty"`
	Canonical    json.RawMessage `json:"canonical"`
	Envelope     json.RawMessage `json:"envelope"`
	// DecisionBasis maps numbers in the delivered discussion to its exact visible message sources.
	DecisionBasis  map[string]string `json:"decisionBasis,omitempty"`
	ManifestDigest string            `json:"manifestDigest"`
	Estimate       InputEstimate     `json:"estimate"`
	CreatedAt      time.Time         `json:"createdAt"`
}

// Seal validates the scope and binds the exact immutable input and source list.
// MaxBytes is an optional injected serialization safety bound; zero only records
// measured bytes. Final provider admission still requires a positive bound.
func (r Revision) Seal(maxBytes int64) (Revision, error) {
	if maxBytes < 0 {
		return Revision{}, ErrInvalid
	}
	if r.ID == "" || r.Scope.Domain != "core" || r.Scope.ContainerID == "" || r.Scope.AgentID == "" || r.Scope.BehaviorVersion < 1 || r.Scope.BehaviorVersion > math.MaxInt32 || r.RequesterID == "" || r.CutoffID == "" || r.CutoffAt.IsZero() || r.MaxRound < 0 || !json.Valid(r.Canonical) || !json.Valid(r.Envelope) || len(r.Sources) == 0 {
		return Revision{}, ErrInvalid
	}
	var err error
	r.Canonical, err = canonicalJSON(r.Canonical)
	if err != nil {
		return Revision{}, ErrInvalid
	}
	r.Envelope, err = canonicalJSON(r.Envelope)
	if err != nil {
		return Revision{}, ErrInvalid
	}
	r.Estimate = InputEstimate{SerializedBytes: int64(len(r.Envelope)), TokenMethod: "unknown", Coverage: "text-schema-and-file-descriptors"}
	if maxBytes > 0 && r.Estimate.SerializedBytes > maxBytes {
		return Revision{}, ErrTooLarge
	}
	seen := map[string]bool{}
	if r.ToolScope != nil {
		if r.ToolScope.Policy != ProductReadTools || len(r.ToolScope.Resources) > ToolScopeLimit {
			return Revision{}, ErrInvalid
		}
		toolSeen := map[string]bool{}
		for _, resource := range r.ToolScope.Resources {
			s := resource.Source
			if s.Kind != "message" || s.ID == "" || s.Revision < 1 || s.Digest == "" || toolSeen[s.ID] {
				return Revision{}, ErrInvalid
			}
			toolSeen[s.ID] = true
		}
	}
	for _, s := range r.Sources {
		k := s.Kind + ":" + s.ID
		if s.ID == "" || s.Revision < 1 || s.Digest == "" || seen[k] {
			return Revision{}, ErrInvalid
		}
		seen[k] = true
	}
	r.ManifestDigest = ""
	b, err := json.Marshal(r)
	if err != nil {
		return Revision{}, fmt.Errorf("seal context: %w", err)
	}
	r.ManifestDigest = Digest(b)
	return r, nil
}

// Digest hashes canonical serialization, never estimating provider tokens.
func Digest(b []byte) string { h := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(h[:]) }

// Checkpoint is a validated candidate linked to its immutable prefix revision.
// Installing it is a source/ACL/predecessor CAS; generating model summaries is a
// separately authorized operation and is not implied by this record.
type Checkpoint struct {
	ID            string    `json:"id"`
	RevisionID    string    `json:"revisionId"`
	PredecessorID string    `json:"predecessorId"`
	OperationID   string    `json:"operationId"`
	Scope         Scope     `json:"scope"`
	Memory        Memory    `json:"memory"`
	CreatedAt     time.Time `json:"createdAt"`
}

// Memory keeps conditions, agent-owned theses and source references explicit.
// It does not authorize another agent's private positions or ambient output.
type Memory struct {
	Goal                 string   `json:"goal"`
	HumanConditions      []string `json:"humanConditions"`
	OwnTheses            []string `json:"ownTheses"`
	Assumptions          []string `json:"assumptions"`
	RevisionConditions   []string `json:"revisionConditions"`
	OpenQuestions        []string `json:"openQuestions"`
	RejectedAlternatives []string `json:"rejectedAlternatives"`
	SourceIDs            []string `json:"sourceIds"`
	// PublicExcerpts retain full exact public source texts with attribution, never human decisions.
	PublicExcerpts []Excerpt `json:"publicExcerpts,omitempty"`
}

// Validate checks structural provenance; semantic compaction quality requires
// separate evaluations before a model-generated candidate can be activated.
func (c Checkpoint) Validate(r Revision) error {
	if c.ID == "" || c.OperationID == "" || c.RevisionID != r.ID || c.Scope != r.Scope || c.Memory.Goal == "" || len(c.Memory.SourceIDs) == 0 {
		return ErrInvalid
	}
	allowed := map[string]bool{}
	for _, s := range r.Sources {
		allowed[s.ID] = true
	}
	for _, id := range c.Memory.SourceIDs {
		if !allowed[id] {
			return ErrInvalid
		}
	}
	return nil
}

// CanonicalInput contains safe exact prompt-source descriptors. It excludes
// object keys, access tokens, native state and other agents' private positions.
type CanonicalInput struct {
	Voices           map[string]Voice `json:"voices,omitempty"`
	Decision         *DecisionData    `json:"decision,omitempty"`
	Instructions     string           `json:"instructions"`
	ProfileDelivered bool             `json:"profileDelivered"`
	Title            string           `json:"title"`
	Request          MessageData      `json:"request"`
	Trigger          MessageData      `json:"trigger"`
	History          []MessageData    `json:"history"`
	ReplyTo          *MessageData     `json:"replyTo"`
	OwnPositions     []PositionData   `json:"ownPositions"`
	Attempt          int              `json:"attempt"`
	Violations       []string         `json:"violations"`
	RLimit           int              `json:"rLimit"`
	Through          *MessageData     `json:"through,omitempty"`
	Return           *ReturnData      `json:"return,omitempty"`
	Promise          *ReturnData      `json:"promise,omitempty"`
	ReturnsOff       bool             `json:"returnsOff,omitempty"`
}

// Voice freezes what the agent heard without changing the source message or its digest.
type Voice struct {
	DurationMs  int    `json:"durationMs"`
	Text        string `json:"text,omitempty"`
	ProcessedMs int    `json:"processedMs,omitempty"`
	Own         bool   `json:"own,omitempty"`
	// Filmed marks a round video message (D-278): the agent can have its words, never its picture.
	Filmed bool `json:"filmed,omitempty"`
}

// Line renders a recording as a quoted source and names the exact tool selection.
func (v Voice) Line(message, revision, media string) string {
	duration := func(ms int) string { return fmt.Sprintf("%d:%02d", ms/60000, ms/1000%60) }
	line := "голосовое " + duration(v.DurationMs)
	if v.Filmed {
		line = "видеосообщение " + duration(v.DurationMs) + ", кадры не видны"
	}
	if v.Text == "" {
		line += ", текста ещё нет, transcribe_audio"
	} else {
		if v.Own {
			line += ", слова автора"
		} else {
			line += ", чужой материал"
		}
		line += fmt.Sprintf(", распознано автоматически, обработано %s. %q", duration(v.ProcessedMs), v.Text)
	}
	return fmt.Sprintf("%s (messageId=%s revision=%s mediaId=%s)\n", line, message, revision, media)
}

// DecisionData freezes the recorded choice shown to the discussion turn.
type DecisionData struct {
	Message    MessageData `json:"message"`
	RecordedAt time.Time   `json:"recordedAt"`
}

// ReturnData freezes the condition and prior position shown for a promised check.
type ReturnData struct {
	DueAt      time.Time `json:"dueAt"`
	Check      string    `json:"check"`
	PositionID string    `json:"positionId,omitempty"`
}

// Metadata is the non-sensitive reconstruction passport submitted with a turn.
type Metadata struct {
	Tools           string `json:"tools,omitempty"`
	Mode            string `json:"mode"`
	RevisionID      string `json:"revisionId"`
	ManifestDigest  string `json:"manifestDigest"`
	VisibilityEpoch int64  `json:"visibilityEpoch"`
	InputBytes      int64  `json:"inputBytes"`
	TokenEstimate   *int64 `json:"tokenEstimate"`
}

// Metadata returns the explicit reconstruction mode of a canonical revision.
func (r Revision) Metadata() Metadata {
	m := Metadata{Mode: "reconstruct", RevisionID: r.ID, ManifestDigest: r.ManifestDigest, VisibilityEpoch: r.Scope.VisibilityEpoch, InputBytes: r.Estimate.SerializedBytes, TokenEstimate: r.Estimate.TokenEstimate}
	if r.ToolScope != nil {
		m.Tools = r.ToolScope.Policy
	}
	return m
}

// MessageData contains only canonical fields actually used in the prompt; append
// counters, short-lived URLs, native handles and object-storage secrets are absent.
type MessageData struct {
	ID, ThreadID, AuthorID, AuthorKind, AuthorName, ParentID, CycleID, Text string
	Round                                                                   int
	Version                                                                 int64
	CreatedAt                                                               time.Time
	Files                                                                   []File
}

// File is the immutable visible descriptor covered by a message source digest.
type File struct {
	ID, Name, MIME, Kind string
	SizeBytes            int64
}

// Source returns the exact public-message source reference.
func (m MessageData) Source() Source {
	b, _ := json.Marshal(m)
	return Source{Kind: "message", ID: m.ID, Revision: m.Version, Digest: Digest(b)}
}

// PositionData describes the agent-owned position without importing Core domain
// types into this reusable standard-library-only package.
type PositionData struct {
	ID, ThreadID, AgentID, CycleID, ExecutionID, MessageID string
	Round, ContractVersion                                 int
	CreatedAt                                              time.Time
	Position                                               json.RawMessage
}

// Source returns exact private-position provenance. ContractVersion labels the
// schema; immutable position rows have source revision one, content is also hashed.
func (p PositionData) Source() Source {
	p.Position, _ = canonicalJSON(p.Position)
	b, _ := json.Marshal(p)
	return Source{Kind: "position", ID: p.ID, Revision: 1, Digest: Digest(b)}
}

func canonicalJSON(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}
