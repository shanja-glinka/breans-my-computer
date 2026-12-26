// Package servicev1 carries personal service selections and untrusted answers without credentials.
package servicev1

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

const (
	// Path accepts one admitted operation from Messenger.
	Path = wire.MachinePathPrefix + "services:use"
	// PreviewPath resolves an exact action without contacting its server.
	PreviewPath = wire.MachinePathPrefix + "services:preview"
	// RouteClass scopes machine assertions to personal services.
	RouteClass = "services"
	// ReturnPath receives the authorization server's browser redirect.
	ReturnPath = "/api/v1/services/return"
	// ClientPath publishes Breans client metadata.
	ClientPath = "/api/v1/services/client.json"
	// MaxText bounds an answer in UTF-8 bytes.
	MaxText = 24000
	// MaxArguments bounds the original object before decoding.
	MaxArguments = 16 << 10
)

// Operations select local discovery or an external action.
const (
	OpList   = "list"
	OpTool   = "tool"
	OpRead   = "read"
	OpChange = "change"
)

// Outcome codes contain no remote error details.
const (
	Disabled      = "disabled"
	NoneConnected = "none_connected"
	NotFound      = "not_found"
	ToolNotFound  = "tool_not_found"
	UseChange     = "use_change"
	Arguments     = "arguments"
	SignIn        = "sign_in"
	Forbidden     = "forbidden"
	Unavailable   = "unavailable"
	Timeout       = "timeout"
	Unknown       = "unknown"
	Limit         = "limit"
	ServiceError  = "service_error"
	MailWasRead   = "mail_was_read"
	ChangeInChat  = "change_in_chat"
	PressRequired = "press_required"
	Changed       = "changed"
	LoginChanged  = "login_changed"
)

// Args is the model-visible input. Authority and approval come only from the caller.
type Args struct {
	Op        string          `json:"op"`
	Service   string          `json:"service,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	Words     string          `json:"words,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ErrInvalid rejects incomplete, ambiguous or oversized selections.
var ErrInvalid = errors.New("invalid service arguments")

// Validate accepts only the fields belonging to the selected operation.
func (a Args) Validate() error {
	if len(a.Service) > 512 || len(a.Tool) > 256 || len(a.Words) > 512 || strings.ContainsAny(a.Service+a.Tool+a.Words, "\x00\r\n") {
		return ErrInvalid
	}
	if a.Op == OpList && a.Service == "" && a.Tool == "" && len(a.Arguments) == 0 {
		return nil
	}
	if a.Service == "" || a.Tool == "" || a.Words != "" {
		return ErrInvalid
	}
	if a.Op == OpTool && len(a.Arguments) == 0 {
		return nil
	}
	if (a.Op == OpRead || a.Op == OpChange) && len(a.Arguments) <= MaxArguments && object(a.Arguments) {
		return nil
	}
	return ErrInvalid
}

// object rejects duplicate names at any depth so the preview and the remote parser agree.
func object(raw []byte) bool {
	raw = bytes.TrimSpace(raw)
	if !utf8.Valid(raw) || !json.Valid(raw) || raw[0] != '{' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return value(dec, 0)
}

func value(dec *json.Decoder, depth int) bool {
	if depth > 64 {
		return false
	}
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for dec.More() {
		if tok == json.Delim('{') {
			k, e := dec.Token()
			name, ok := k.(string)
			if e != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !value(dec, depth+1) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

// DecodeArgs strictly decodes a tool invocation from the model.
func DecodeArgs(raw []byte) (Args, error) {
	var a Args
	if len(raw) > MaxArguments+2048 || !object(raw) {
		return a, ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&a) != nil {
		return Args{}, ErrInvalid
	}
	return a, a.Validate()
}

// Request binds a selection to its authenticated owner and the exact preview the owner saw.
type Request struct {
	wire.Header
	OwnerID        string `json:"ownerId"`
	Key            string `json:"key"`
	TurnID         string `json:"turnId,omitempty"`
	Args           Args   `json:"args"`
	ConnectionID   string `json:"connectionId,omitempty"`
	ToolDigest     string `json:"toolDigest,omitempty"`
	AuthEpoch      int64  `json:"authEpoch,omitempty"`
	OwnerAsked     bool   `json:"ownerAsked,omitempty"`
	ReadForeignNow bool   `json:"readForeignNow,omitempty"`
	ReadOwnFiles   bool   `json:"readOwnFiles,omitempty"`
	AfterMail      bool   `json:"afterMail,omitempty"`
}

// NeedsPress keeps an address supplied by the owner from receiving private or unsolicited queries.
func (r Request) NeedsPress(verified, destructive bool) bool {
	return destructive || !verified && (!r.OwnerAsked || r.ReadForeignNow || r.ReadOwnFiles || r.AfterMail)
}

// Listed is one searchable action label.
type Listed struct {
	ConnectionID string `json:"connectionId"`
	Service      string `json:"service"`
	Tool         string `json:"tool"`
	Title        string `json:"title"`
	About        string `json:"about"`
	Changes      bool   `json:"changes"`
}

// Described includes the complete input schema.
type Described struct {
	Listed
	Schema json.RawMessage `json:"schema"`
}

// Response carries either a final outcome or an instruction to poll with the original key.
type Response struct {
	wire.Header
	Code     string     `json:"code,omitempty"`
	Working  bool       `json:"working,omitempty"`
	Services []Listed   `json:"services,omitempty"`
	Total    int        `json:"total,omitempty"`
	Tool     *Described `json:"tool,omitempty"`
	Service  string     `json:"service,omitempty"`
	Text     string     `json:"text,omitempty"`
	Cut      bool       `json:"cut,omitempty"`
	Foreign  bool       `json:"foreign,omitempty"`
}

// Field shows one complete argument as JSON.
type Field struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Preview is the credential-free snapshot for a press or immediate admission.
type Preview struct {
	wire.Header
	Code         string  `json:"code,omitempty"`
	ConnectionID string  `json:"connectionId,omitempty"`
	Service      string  `json:"service"`
	Tool         string  `json:"tool"`
	Title        string  `json:"title"`
	ToolDigest   string  `json:"toolDigest"`
	AuthEpoch    int64   `json:"authEpoch"`
	Verified     bool    `json:"verified"`
	Destructive  bool    `json:"destructive"`
	Fields       []Field `json:"fields"`
}
