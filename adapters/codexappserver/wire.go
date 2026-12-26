package codexappserver

import (
	"encoding/json"
	"strings"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// codeMethodNotFound is the JSON-RPC code of a request the host does not serve.
const codeMethodNotFound = -32601

// sandboxPolicy selects Codex's per-turn sandbox.
type sandboxPolicy struct {
	Type string `json:"type"`
}

// rpcMessage is one line of the server's stdout: a response when ID is set and Method is not, a notification when Method is
// set and ID is not, and a server request when both are set.
type rpcMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

// rpcError is the error object of a response.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// rpcRequest is an outgoing request, or a notification when ID is nil.
type rpcRequest struct {
	ID     *int64 `json:"id,omitempty"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

// rpcReply answers a server request under the id the server sent, verbatim.
type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result any             `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

// turnError is the error of a failed turn or an error notification: the server's message and the kind it reports, which
// carries the HTTP status of a network failure when the server gives one.
type turnError struct {
	Message string         `json:"message"`
	Info    codexErrorInfo `json:"codexErrorInfo"`
}

// codexErrorInfo is the kind of a failure the server reports: a word such as "unauthorized", or an object whose one key names
// the kind and whose value may carry the HTTP status of the failed request. Any other shape decodes to the zero value, so an
// unknown kind never drops the notification that carries it.
type codexErrorInfo struct {
	// Variant is the name of the kind, empty when the server reported none the host reads.
	Variant string
	// HTTPStatus is the HTTP status of the failed request, nil when the server reported none.
	HTTPStatus *int64
}

// UnmarshalJSON decodes the word form or the object form of the kind and never fails: an unknown shape leaves the zero value.
func (c *codexErrorInfo) UnmarshalJSON(raw []byte) error {
	*c = codexErrorInfo{}
	var word string
	if json.Unmarshal(raw, &word) == nil {
		c.Variant = word
		return nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || len(object) != 1 {
		return nil
	}
	for name, body := range object {
		c.Variant = name
		var detail struct {
			HTTPStatusCode *int64 `json:"httpStatusCode"`
		}
		if json.Unmarshal(body, &detail) == nil {
			c.HTTPStatus = detail.HTTPStatusCode
		}
	}
	return nil
}

// threadItem is the part of a ThreadItem the host reads; the other fields of an item are not decoded.
type threadItem struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	ClientID  *string `json:"clientId"`
	Text      string  `json:"text"`
	Server    string  `json:"server"`
	Tool      string  `json:"tool"`
	Status    string  `json:"status"`
	Source    string  `json:"source"`
	SavedPath string  `json:"savedPath"`
}

// turnBody is the part of a Turn the host reads. Items is filled only by thread/turns/list.
type turnBody struct {
	ID     string       `json:"id"`
	Status string       `json:"status"`
	Error  *turnError   `json:"error"`
	Items  []threadItem `json:"items"`
}

// turnNotice is the params of turn/started and turn/completed.
type turnNotice struct {
	ThreadID string   `json:"threadId"`
	Turn     turnBody `json:"turn"`
}

// itemNotice is the params of item/started and item/completed.
type itemNotice struct {
	ThreadID string     `json:"threadId"`
	TurnID   string     `json:"turnId"`
	Item     threadItem `json:"item"`
}

// tokenBreakdown is one set of token counters of a thread.
type tokenBreakdown struct {
	InputTokens       int64 `json:"inputTokens"`
	CachedInputTokens int64 `json:"cachedInputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
}

// usageNotice is the params of thread/tokenUsage/updated; only the totals are read.
type usageNotice struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	TokenUsage struct {
		Total tokenBreakdown `json:"total"`
	} `json:"tokenUsage"`
}

// errorNotice is the params of an error notification; WillRetry tells that the server retries the failed request itself.
type errorNotice struct {
	ThreadID  string     `json:"threadId"`
	TurnID    string     `json:"turnId"`
	WillRetry bool       `json:"willRetry"`
	Error     *turnError `json:"error"`
}

// hasID reports whether a message carries an id other than null.
func hasID(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// numericID returns the id of a message when it is an integer, which is the only kind of id this client sends.
func numericID(raw json.RawMessage) (int64, bool) {
	var id int64
	if err := json.Unmarshal(raw, &id); err != nil {
		return 0, false
	}
	return id, true
}

// parseLine decodes one line of stdout; ok is false for a line that is not a JSON object.
func parseLine(line string) (rpcMessage, bool) {
	var msg rpcMessage
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		return rpcMessage{}, false
	}
	return msg, true
}

// reduce maps one notification to the AgentEvent the host acts on. It reports false for a method the host does not use,
// for params it cannot read, and for a user message without a client id, which no input of the host can be matched to.
func reduce(method string, params json.RawMessage, at time.Time) (ports.AgentEvent, bool) {
	switch method {
	case "turn/started", "turn/completed":
		var n turnNotice
		if json.Unmarshal(params, &n) != nil {
			return ports.AgentEvent{}, false
		}
		ev := ports.AgentEvent{Kind: ports.AgentTurnStarted, ThreadID: n.ThreadID, TurnID: n.Turn.ID, At: at}
		if method == "turn/completed" {
			ev.Kind = ports.AgentTurnCompleted
			ev.Status = n.Turn.Status
			if n.Turn.Error != nil {
				ev.Error = n.Turn.Error.Message
				// A completed turn is final: the server retries nothing after it.
				ev.ErrorKind = errorKindOf(n.Turn.Error.Info, n.Turn.Error.Message, false)
			}
		}
		return ev, true
	case "item/started", "item/completed":
		var n itemNotice
		if json.Unmarshal(params, &n) != nil {
			return ports.AgentEvent{}, false
		}
		return reduceItem(method, n, at)
	case "thread/tokenUsage/updated":
		var n usageNotice
		if json.Unmarshal(params, &n) != nil {
			return ports.AgentEvent{}, false
		}
		total := n.TokenUsage.Total
		usage := &ports.AgentUsage{InputTokens: total.InputTokens, CachedInputTokens: total.CachedInputTokens, OutputTokens: total.OutputTokens}
		return ports.AgentEvent{Kind: ports.AgentTokenUsage, ThreadID: n.ThreadID, TurnID: n.TurnID, Usage: usage, At: at}, true
	case "error":
		var n errorNotice
		if json.Unmarshal(params, &n) != nil {
			return ports.AgentEvent{}, false
		}
		ev := ports.AgentEvent{Kind: ports.AgentServerError, ThreadID: n.ThreadID, TurnID: n.TurnID, At: at}
		if n.Error != nil {
			ev.Error = n.Error.Message
			ev.ErrorKind = errorKindOf(n.Error.Info, n.Error.Message, n.WillRetry)
		}
		return ev, true
	}
	return ports.AgentEvent{}, false
}

// errorKindOf maps the kind of a failure the server reported to the kind the host acts on (D-192 M5). The structured fields decide first:
// a lost login (unauthorized) and a limit of the login (usageLimitExceeded, rateLimitExceeded) keep their kind whatever the retry flag says,
// and an HTTP status of the overload family (429, 529, 5xx) is the provider's own state — no switch — whatever the message says (IMPL-087
// R4-05: a 529 whose text happened to name a sign-in was read as a lost login). Only then is the text read: a login without a sign-in (an
// empty CODEX_HOME) is not always reported as unauthorized, so when the message names the missing or refused sign-in the kind is auth_lost
// whatever the variant, and the window shows the login's sign-in command instead of «not answering» (IMPL-087 live r3). A failure to reach
// the provider is provider_network only when the server does not retry it.
func errorKindOf(info codexErrorInfo, message string, willRetry bool) ports.ErrorKind {
	switch info.Variant {
	case "unauthorized":
		return ports.ErrorKindAuthLost
	case "usageLimitExceeded", "rateLimitExceeded":
		return ports.ErrorKindRateLimit
	}
	if info.HTTPStatus != nil && overloadFamily(*info.HTTPStatus) {
		return ""
	}
	if signInMessage(message) {
		return ports.ErrorKindAuthLost
	}
	switch info.Variant {
	case "httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts":
		if willRetry {
			return ""
		}
		return ports.ErrorKindProviderNetwork
	}
	return ""
}

// signInMessage reports whether a Codex error message names a missing or refused sign-in. The phrases are matched in lower case: the texts
// Codex writes for a login without credentials or with a refused token (as codexcli.classify reads them from exec).
func signInMessage(message string) bool {
	lower := strings.ToLower(message)
	for _, m := range [...]string{"401 unauthorized", "unauthorized (401)", "not logged in", "please log in", "log in again", "codex login", "token_expired", "missing bearer", "no auth credentials", "authentication required"} {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// overloadFamily reports whether an HTTP status is the provider's own overload or limit answer: 429, 529 or any 5xx.
func overloadFamily(status int64) bool {
	return status == 429 || status == 529 || (status >= 500 && status <= 599)
}

// reduceItem maps an item notification: a completed user message with its client id, a completed agent message with its
// text, and a tool call when it starts and when it completes: an MCP call is named server.tool, a dynamic tool call by its tool.
func reduceItem(method string, n itemNotice, at time.Time) (ports.AgentEvent, bool) {
	ev := ports.AgentEvent{ThreadID: n.ThreadID, TurnID: n.TurnID, At: at}
	switch n.Item.Type {
	case "userMessage":
		if method != "item/completed" || n.Item.ClientID == nil || *n.Item.ClientID == "" {
			return ports.AgentEvent{}, false
		}
		ev.Kind = ports.AgentUserMessageCompleted
		ev.ClientMessageID = *n.Item.ClientID
		return ev, true
	case "agentMessage":
		if method != "item/completed" {
			return ports.AgentEvent{}, false
		}
		ev.Kind = ports.AgentMessageCompleted
		ev.Text = n.Item.Text
		return ev, true
	case "webSearch":
		ev.Kind = ports.AgentToolCallCompleted
		if method == "item/started" {
			ev.Kind = ports.AgentToolCallStarted
		}
		ev.Tool, ev.Status = ports.WebSearchTool, n.Item.Status
		return ev, true
	case "mcpToolCall", "dynamicToolCall":
		ev.Kind = ports.AgentToolCallCompleted
		if method == "item/started" {
			ev.Kind = ports.AgentToolCallStarted
		}
		ev.Tool = n.Item.Tool
		if n.Item.Type == "mcpToolCall" {
			ev.Tool = n.Item.Server + "." + n.Item.Tool
		}
		ev.Status = n.Item.Status
		return ev, true
	}
	return ports.AgentEvent{}, false
}
