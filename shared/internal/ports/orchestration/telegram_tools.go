package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// TelegramMCPName is the reserved, app-owned MCP server name of the Telegram tools of Breans — My Computer.
const TelegramMCPName = "breans_telegram"

// The Telegram tool names. The read side runs on the host at once and changes nothing; a write tool changes a chat (a message, a reaction or the
// read mark of a chat) and goes through [TelegramWriteGate] first.
const (
	TelegramToolStatus        = "telegram_status"
	TelegramToolLogin         = "telegram_login"
	TelegramToolDialogs       = "telegram_dialogs"
	TelegramToolResolve       = "telegram_resolve"
	TelegramToolHistory       = "telegram_history"
	TelegramToolSearch        = "telegram_search"
	TelegramToolMarkRead      = "telegram_mark_read"
	TelegramToolDownloadMedia = "telegram_download_media"
	TelegramToolSend          = "telegram_send"
	TelegramToolSendMedia     = "telegram_send_media"
	TelegramToolReply         = "telegram_reply"
	TelegramToolForward       = "telegram_forward"
	TelegramToolReact         = "telegram_react"
	TelegramToolEdit          = "telegram_edit"
	TelegramToolDelete        = "telegram_delete"
)

// TelegramReadToolNames returns a fresh copy of the read-side tool names, in the order they are offered.
func TelegramReadToolNames() []string {
	return []string{TelegramToolStatus, TelegramToolLogin, TelegramToolDialogs, TelegramToolResolve, TelegramToolHistory, TelegramToolSearch, TelegramToolDownloadMedia}
}

// TelegramWriteToolNames returns a fresh copy of the write-side tool names, in the order they are offered.
func TelegramWriteToolNames() []string {
	return []string{TelegramToolSend, TelegramToolSendMedia, TelegramToolReply, TelegramToolForward, TelegramToolReact, TelegramToolMarkRead, TelegramToolEdit, TelegramToolDelete}
}

// TelegramToolNames returns a fresh copy of every Telegram tool name: the read side first, then the write side.
func TelegramToolNames() []string {
	return append(TelegramReadToolNames(), TelegramWriteToolNames()...)
}

// IsTelegramWriteTool reports whether name is a write-side Telegram tool, one that needs a grant from the write gate before it runs.
func IsTelegramWriteTool(name string) bool {
	return slices.Contains(TelegramWriteToolNames(), name)
}

// TelegramToolSpec is one Telegram tool as the model and the MCP server see it; it is the one definition of the frozen catalogue
// ([loopv1.TelegramToolSpec]), so the host serves exactly what Messenger freezes.
type TelegramToolSpec = loopv1.TelegramToolSpec

// TelegramToolSpecs returns the specs of every Telegram tool in the order of [TelegramToolNames]. Each call builds fresh schemas.
func TelegramToolSpecs() []TelegramToolSpec { return loopv1.TelegramToolSpecs() }

// TelegramToolSpecOf returns the spec of one Telegram tool, and false for a name that no Telegram tool has.
func TelegramToolSpecOf(name string) (TelegramToolSpec, bool) {
	for _, spec := range TelegramToolSpecs() {
		if spec.Name == name {
			return spec, true
		}
	}
	return TelegramToolSpec{}, false
}

// TelegramWriteCall is what the write gate authorizes before Telegram sees a write: the tool, the action key of the call,
// the digest of its arguments, the target peer and a short summary the owner can read.
type TelegramWriteCall struct {
	// Tool is the write tool name.
	Tool string
	// ActionKey identifies the call; a retry of the same action carries the same key.
	ActionKey string
	// ArgsDigest is the hex SHA-256 of the raw arguments of the call.
	ArgsDigest string
	// Peer is the target reference of the call.
	Peer string
	// Summary is a short text the owner can read to decide, without secrets.
	Summary string
	// Text is the text the owner is shown in the mark of the write: the message text, the caption of a file or the emoji of a reaction. It is
	// not part of ArgsDigest; empty for a forward, a delete or a mark read.
	Text string
	// PeerTitle is the name of the chat as Telegram reads it (a title or a @username); empty when the host could not read it. It is the chat name
	// the owner is shown in the mark of the write, and it is not part of ArgsDigest.
	PeerTitle string
}

// TelegramWriteGrant is the permission of one write call. GrantID names the grant in the gate's records, and RandomID is the
// Telegram random id of the call: a call that sends several messages uses RandomID plus the index of each message.
type TelegramWriteGrant struct {
	// GrantID names the grant in the records of the gate.
	GrantID string
	// RandomID is the Telegram random id of the call; it is never zero.
	RandomID int64
	// Signer is the name the signature of a Work attempt's sends carries: the read-scope probe of the work core returns the role of the attempt
	// (IMPL-084 phase 7 A12). Empty elsewhere.
	Signer string
	// Prior is the recorded outcome of an earlier run of this same grant, set by a gate that keeps the outcomes of its grants. A grant with a
	// Prior is never run again, because an edit, a reaction, a read mark or a delete carries no random id and would change the chat once more: the
	// caller answers with the recorded outcome. An earlier run that has no outcome (it may still be running, or the host stopped in the middle)
	// is recorded as [TelegramWriteUnknown] and stays closed until the owner reconciles it. Nil on a grant given for the first time.
	Prior *TelegramWriteReceipt
}

// TelegramWriteStatus is the outcome of a write call as it is reported to the gate.
type TelegramWriteStatus string

const (
	// TelegramWriteConfirmed means Telegram accepted the write, or already had it.
	TelegramWriteConfirmed TelegramWriteStatus = "confirmed"
	// TelegramWriteUnknown means the write may or may not have reached Telegram.
	TelegramWriteUnknown TelegramWriteStatus = "unknown"
	// TelegramWriteFailed means Telegram refused the write before it changed anything.
	TelegramWriteFailed TelegramWriteStatus = "failed"
)

// TelegramWriteReceipt is the outcome of one write call: its status, the message ids Telegram gave, the chat it went to, the name the
// owner reads for that chat, the safe code of a failure and the error text of a failure. The error text carries no secret.
type TelegramWriteReceipt struct {
	// Status is the outcome of the call.
	Status TelegramWriteStatus
	// MessageIDs are the message ids Telegram gave; empty when it gave none.
	MessageIDs []int
	// PeerRef is the canonical reference of the chat the write went to.
	PeerRef string
	// Peer is the name the owner reads for that chat: its title, or its @username. It is empty when no name is known, and never the text
	// of the write.
	Peer string
	// Code is the safe code of a failure, a short lower-case word of the client error class such as flood_wait; empty when there is none.
	Code string
	// Error is the text of a failure, empty for a confirmed write.
	Error string
}

// TelegramWriteGate authorizes every write before Telegram sees it and records what became of it. Authorize refuses a call
// with an error; Report records the receipt of a granted call and is called once for each grant.
type TelegramWriteGate interface {
	// Authorize grants one write call or refuses it with an error; a refused call is never sent.
	Authorize(ctx context.Context, call TelegramWriteCall) (TelegramWriteGrant, error)
	// Report records the receipt of the call that holds grant.
	Report(ctx context.Context, grant TelegramWriteGrant, receipt TelegramWriteReceipt) error
}

// TelegramCodeRateLimited is the code of the refusal of a write that comes after too many writes of the account in a short time. The core limits the
// rate of its own writes before Telegram does: nothing was sent, and the same call may be made again after the wait the sentence names.
const TelegramCodeRateLimited = "telegram_send_rate_limited"

// TelegramReadScopeTool is the tool name of the probe the host sends to the work core before it offers the Telegram tools to a Work attempt: it asks
// whether the attempt serves the owner's own assignment in the owner's private Work, the audience a write is held to as well. It is not a tool
// of the catalogue, it changes nothing and the work core records no grant for it.
const TelegramReadScopeTool = loopv1.ToolTelegramReadScope

// TelegramCodeHeld is the code of a refusal that says an earlier write of the owner or of the Work has no receipt yet. It is the one refusal a
// write gate retries: the earlier write is usually reported within seconds.
const TelegramCodeHeld = "telegram_send_held"

// TelegramWriteRefused is the typed refusal of a write by the authority behind a gate (Messenger for the live loop, the work core for a Work). The
// write was not sent. Code is stable; Message is the sentence the model reads.
type TelegramWriteRefused struct {
	// Code is the stable code of the refusal.
	Code string
	// Message is the sentence the model reads.
	Message string
}

// Error returns the sentence of the refusal, with its code when there is one.
func (e *TelegramWriteRefused) Error() string {
	switch {
	case e.Message == "" && e.Code == "":
		return "the write was refused and nothing was sent"
	case e.Code == "":
		return e.Message + " Nothing was sent."
	case e.Message == "":
		return "the write was refused (" + e.Code + ") and nothing was sent"
	}
	return e.Message + " (" + e.Code + ") Nothing was sent."
}

// WorkTelegramCaller is the link of the host to the Telegram write gate of the work core of this computer. The binding names the Work attempt;
// the work core finds the Work and the item from it, so the model never names them. A refusal of the work core is a [*TelegramWriteRefused]; any
// other error is a failure of the link, and then nothing may be sent.
type WorkTelegramCaller interface {
	// TelegramAuthorize asks the work core to admit one write of the attempt.
	TelegramAuthorize(ctx context.Context, binding WorkParticipantBinding, call TelegramWriteCall) (TelegramWriteGrant, error)
	// TelegramReport gives the work core the receipt of a granted write.
	TelegramReport(ctx context.Context, binding WorkParticipantBinding, grant TelegramWriteGrant, receipt TelegramWriteReceipt) error
}

// TelegramToolService answers one Telegram tool call of a turn. The scope names the turn or the attempt the call belongs to; the write
// identity of a call derives from it and from the canonical arguments, never from a per-call id (see the host's TelegramTools).
type TelegramToolService interface {
	// Call runs the tool for the scope and returns the text the model reads, or an error the model reads too.
	Call(ctx context.Context, tool, scope string, args json.RawMessage) (string, error)
}

// TelegramToolServerFactory starts one attempt-scoped loopback MCP server that offers exactly the named Telegram tools and passes every
// call to svc with the scope of the attempt.
type TelegramToolServerFactory interface {
	// Start opens the server, or refuses the start with an error before any listener opens.
	Start(ctx context.Context, tools []string, scope string, svc TelegramToolService) (ToolSession, error)
}

// ValidateTelegramTransport checks the host-issued Telegram tools of a turn before any CLI starts. A turn without them passes. Otherwise the
// endpoint must be the private loopback server of the host, the token must be present, and the tools must be a non-empty list of distinct
// Telegram tools. Unlike the assistant tools, Telegram tools may share a Work turn with the Work skills; they never share a turn with the
// assistant tools.
func ValidateTelegramTransport(t Turn) error {
	if t.TelegramMCPAddress == "" && t.TelegramMCPToken == "" && len(t.TelegramTools) == 0 {
		return nil
	}
	u, err := url.Parse(t.TelegramMCPAddress)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || t.TelegramMCPToken == "" || !validTelegramTools(t.TelegramTools) {
		return errors.New("telegram tools require the complete host-issued tool list and private loopback transport")
	}
	if t.AssistantMCPAddress != "" || t.AssistantMCPToken != "" || len(t.AssistantTools) != 0 {
		return errors.New("telegram tools cannot share a turn with the assistant tools")
	}
	return nil
}

// validTelegramTools reports whether names is a non-empty list of Telegram tools, each named once.
func validTelegramTools(names []string) bool {
	if len(names) == 0 {
		return false
	}
	known := TelegramToolNames()
	for i, name := range names {
		if !slices.Contains(known, name) || slices.Contains(names[:i], name) {
			return false
		}
	}
	return true
}
