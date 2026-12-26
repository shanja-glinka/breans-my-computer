package claudesession

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"unicode"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// maxImageBytes bounds one image input, as Claude Code does.
const maxImageBytes = 5 << 20

// outLine is one stdout line of a Claude Code process, reduced to the fields the host reads.
type outLine struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	IsError         bool            `json:"is_error"`
	Usage           json.RawMessage `json:"usage"`
	ParentToolUseID string          `json:"parent_tool_use_id"`
	CommandUUID     string          `json:"command_uuid"`
	State           string          `json:"state"`
	Message         json.RawMessage `json:"message"`
	Response        json.RawMessage `json:"response"`
	// Error is the word an assistant line carries for a refusal of the provider; raw, since another line may hold an object here.
	Error json.RawMessage `json:"error"`
	// RateLimitInfo is the limit of the login of a rate_limit_event line; "rejected" means that it is used up.
	RateLimitInfo *struct {
		Status   string          `json:"status"`
		ResetsAt json.RawMessage `json:"resetsAt"`
	} `json:"rate_limit_info"`
}

// outBlock is one content block of an assistant message or of a user line.
type outBlock struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
}

// resultUsage is the usage a result line reports for its turn.
type resultUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

// inputLine is the stdin line of one user message; its uuid is the client id of the input.
type inputLine struct {
	Type      string      `json:"type"`
	Message   userMessage `json:"message"`
	UUID      string      `json:"uuid"`
	SessionID string      `json:"session_id"`
}

// userMessage is the message of an input line.
type userMessage struct {
	Role    string       `json:"role"`
	Content []inputBlock `json:"content"`
}

// inputBlock is one content block of an input: text, or an image as base64.
type inputBlock struct {
	Type   string       `json:"type"`
	Text   string       `json:"text,omitempty"`
	Source *imageSource `json:"source,omitempty"`
}

// imageSource is the base64 source of an image block.
type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

// controlRequest is a control request the host writes to the process.
type controlRequest struct {
	Type      string      `json:"type"`
	RequestID string      `json:"request_id"`
	Request   controlBody `json:"request"`
}

// controlBody is the body of a control request.
type controlBody struct {
	Subtype string `json:"subtype"`
}

// encodeInput returns the stdin line of one user input: the text, then the images as base64 blocks, under the client id as uuid.
// An input with neither text nor image is refused.
func encodeInput(in ports.TurnInput) (string, error) {
	content := make([]inputBlock, 0, 1+len(in.Images))
	if in.Text != "" {
		content = append(content, inputBlock{Type: "text", Text: in.Text})
	}
	for _, path := range in.Images {
		block, err := imageBlock(path)
		if err != nil {
			return "", err
		}
		content = append(content, block)
	}
	if len(content) == 0 {
		return "", errors.New("claude input is empty")
	}
	raw, err := json.Marshal(inputLine{Type: "user", Message: userMessage{Role: "user", Content: content}, UUID: in.ClientMessageID})
	if err != nil {
		return "", errors.New("claude input is not encodable")
	}
	return string(raw), nil
}

// handsInput protects literal file mentions and leading slash commands from Claude's input processing.
func handsInput(in ports.TurnInput) ports.TurnInput {
	const joiner = "\u2060"
	text := strings.ReplaceAll(in.Text, "@", "@"+joiner)
	if rest := strings.TrimLeftFunc(text, unicode.IsSpace); strings.HasPrefix(rest, "/") {
		offset := len(text) - len(rest)
		text = text[:offset] + joiner + rest
	}
	in.Text = text
	return in
}

// imageBlock reads one local image of an input. A file over 5 MiB, unreadable, or of a type Claude Code does not take is refused
// before anything is written. The error names no path.
func imageBlock(path string) (inputBlock, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the host names the local image it attaches to its own input.
	if err != nil {
		return inputBlock{}, errors.New("claude image input is unreadable")
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
	if err != nil {
		return inputBlock{}, errors.New("claude image input is unreadable")
	}
	if len(raw) > maxImageBytes {
		return inputBlock{}, errors.New("claude image input exceeds 5 MiB")
	}
	mediaType := imageType(raw)
	if mediaType == "" {
		return inputBlock{}, errors.New("claude image input has an unsupported type")
	}
	return inputBlock{Type: "image", Source: &imageSource{Type: "base64", MediaType: mediaType, Data: base64.StdEncoding.EncodeToString(raw)}}, nil
}

// imageType returns the media type of an image by its signature, or "" for a type Claude Code does not take.
func imageType(raw []byte) string {
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(raw, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg"
	case bytes.HasPrefix(raw, []byte("GIF87a")), bytes.HasPrefix(raw, []byte("GIF89a")):
		return "image/gif"
	case len(raw) >= 12 && bytes.HasPrefix(raw, []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")):
		return "image/webp"
	}
	return ""
}
