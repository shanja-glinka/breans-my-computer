package producttools

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
)

// Catalog names the only production conversational tool policy.
const Catalog = contextstate.ProductReadTools

// ObserveOnlyFeature marks a host that enforces observe-only Chat and ephemeral helper dispatches.
const ObserveOnlyFeature = "chat_observe_only_v1"

// AttachmentText requests a text-only derivative, for example the audio
// transcript of a video or the live session's text-only read catalogue.
const AttachmentText = "text"

// Limits bound product calls independently of the provider's internal loop.
const (
	MaxPage = 40
	// ToolFramingBytes reserves fixed catalog/schema framing outside selected bytes.
	ToolFramingBytes int64 = 8 << 10
	MaxCalls               = 64
	MaxResultBytes   int64 = 8 << 20
	// MaxMemoryCallBytes bounds the raw operation list of one [OpRecordMemory] call: eight operations of at most 400 bytes of
	// text each with their framing (D-157 item 1), after the JSON encoding of every hop, which may spell a character of the text as a
	// six-byte escape (\u003c), so every list the memory accepts passes.
	MaxMemoryCallBytes = 24 << 10
)

// OpRecordMemory is the one writing operation of the catalog: the main session of a personal conversation records, changes or
// deletes entries of the conversation memory (D-163 item 1). The origin applies it with the same owner and the same checks as the
// memory of a chat result (D-157), once per CallID; every other operation only reads. A funded chat turn's read path refuses it.
const OpRecordMemory = "record_memory"

// OpTranscribeAudio requests the text of one selected recording.
const OpTranscribeAudio = "transcribe_audio"

// OpWorkPortfolio reads current portfolio metadata only for an explicitly authorized owner input.
const OpWorkPortfolio = "work_portfolio"

// PortfolioCursorLimit bounds the sealed cursor, including its authentication overhead.
const PortfolioCursorLimit = 128

// Errors distinguish unavailable reads from a fabricated successful result.
var (
	ErrInvalid     = errors.New("invalid product tool call")
	ErrDenied      = errors.New("product tool source or authority changed")
	ErrBudget      = errors.New("product tool input budget exhausted")
	ErrUnsupported = errors.New("product tool representation unsupported")
)

// Call selects a single pinned resource, never an arbitrary path or URL.
type Call struct {
	CallID string `json:"callId"`
	// WorkTaskID and WorkScopeDigest are selections, never machine authority.
	WorkTaskID      string `json:"workTaskId,omitempty"`
	WorkScopeDigest string `json:"workScopeDigest,omitempty"`
	// RemainingBytes is assigned by the host, absent from model tool arguments.
	RemainingBytes  int64  `json:"remainingBytes"`
	Operation       string `json:"operation"`
	MessageID       string `json:"messageId,omitempty"`
	Revision        int64  `json:"revision,omitempty"`
	MediaID         string `json:"mediaId,omitempty"`
	PortfolioCursor string `json:"portfolioCursor,omitempty"`
	Cursor          int    `json:"cursor,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Representation  string `json:"representation,omitempty"`
	// Recheck validates current access and source version without returning content.
	Recheck bool `json:"recheck,omitempty"`
	// Memory is the operation list of an [OpRecordMemory] call, in the shape of the "memory" list of a chat result; it is
	// empty for every other operation.
	Memory json.RawMessage `json:"memory,omitempty"`
}

// Validate rejects broadened or ambiguous requests before origin storage reads.
func (c Call) Validate() error {
	if c.CallID == "" || len(c.CallID) > 128 || (c.WorkTaskID == "") != (c.WorkScopeDigest == "") || len(c.WorkTaskID) > 128 || len(c.WorkScopeDigest) > 128 || len(c.MessageID) > 128 || len(c.MediaID) > 128 {
		return ErrInvalid
	}
	if c.Operation != OpRecordMemory && len(c.Memory) != 0 {
		return ErrInvalid
	}
	if c.Operation != OpWorkPortfolio && c.PortfolioCursor != "" {
		return ErrInvalid
	}
	switch c.Operation {
	case OpWorkPortfolio:
		if c.WorkTaskID == "" || len(c.PortfolioCursor) > PortfolioCursorLimit || c.MessageID != "" || c.MediaID != "" || c.Revision != 0 || c.Cursor != 0 || c.Limit != 0 || c.Representation != "" || c.Recheck {
			return ErrInvalid
		}
	case OpRecordMemory:
		// Only an automatic input of the main session writes (a funded chat turn writes with its result), it selects nothing to
		// read and is never a recheck of a cached read; its list is bounded JSON.
		if c.WorkTaskID == "" || len(c.Memory) == 0 || len(c.Memory) > MaxMemoryCallBytes || !json.Valid(c.Memory) || c.MessageID != "" || c.MediaID != "" ||
			c.Revision != 0 || c.Cursor != 0 || c.Limit != 0 || c.Representation != "" || c.Recheck {
			return ErrInvalid
		}
	case "list_resources":
		if c.Cursor < 0 || c.Cursor > contextstate.ToolScopeLimit || c.Limit < 1 || c.Limit > MaxPage || c.MessageID != "" || c.MediaID != "" || c.Revision != 0 || c.Representation != "" || c.Recheck {
			return ErrInvalid
		}
	case "read_message":
		if c.MessageID == "" || c.Revision < 1 || c.MediaID != "" || c.Cursor != 0 || c.Limit != 0 || c.Representation != "" {
			return ErrInvalid
		}
	case "read_attachment", OpTranscribeAudio:
		if c.Operation == OpTranscribeAudio && c.Representation != "" {
			return ErrInvalid
		}
		if c.MessageID == "" || c.Revision < 1 || c.MediaID == "" || c.Cursor != 0 || c.Limit != 0 {
			return ErrInvalid
		}
		if c.Representation != "" && c.Representation != "content" && c.Representation != "original" && c.Representation != AttachmentText {
			return ErrUnsupported
		}
	default:
		return ErrInvalid
	}
	return nil
}

// Result carries truthful metadata, selected text or one bounded content block.
type Result struct {
	// HumanSource and OwnSource are origin-only authorship facts for selected files.
	HumanSource bool                        `json:"-"`
	OwnSource   bool                        `json:"-"`
	Voice       *toolv1.VoiceRead           `json:"voice,omitempty"`
	Resources   []contextstate.ToolResource `json:"resources,omitempty"`
	NextCursor  *int                        `json:"nextCursor,omitempty"`
	Truncated   bool                        `json:"truncated,omitempty"`
	Source      *contextstate.Source        `json:"source,omitempty"`
	Message     *contextstate.MessageData   `json:"message,omitempty"`
	File        *contextstate.File          `json:"file,omitempty"`
	Data        []byte                      `json:"data,omitempty"`
	MIME        string                      `json:"mime,omitempty"`
	Status      string                      `json:"status,omitempty"`
	Reason      string                      `json:"reason,omitempty"`
	// LocalPath is set only by the worker after selected original materialization.
	LocalPath      string `json:"localPath,omitempty"`
	Representation string `json:"representation,omitempty"`
	// Memory is the outcome of an [OpRecordMemory] call, one element per operation in order.
	Memory []MemoryOutcome `json:"memory,omitempty"`
}

// MemoryOutcome is the outcome of one memory operation: applied with the id of its entry, or refused with a bounded reason code.
// It never echoes the text the model proposed.
type MemoryOutcome struct {
	Op      string `json:"op"`
	EntryID string `json:"entryId,omitempty"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
}

// UsedSource records admitted disclosure before content crosses its origin.
type UsedSource struct {
	RunID, ExecutionID, CallID string
	Source                     contextstate.Source
	MediaID, BindingDigest     string
	AdmittedAt                 time.Time
}
