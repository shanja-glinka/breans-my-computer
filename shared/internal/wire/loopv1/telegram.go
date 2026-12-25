package loopv1

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// The Telegram tools of the owner's personal assistant (IMPL-084 phase 3). They join the frozen catalogue of the computer profiles only: a
// group turn and a profile without the owner's computer never see them. Their input schemas are the strict schemas of the host's
// Telegram service; the names here are the same strings as the host's tool names.
const (
	// ToolTelegramStatus reports whether Telegram is configured on the owner's computer and whether it is logged in.
	ToolTelegramStatus = "telegram_status"
	// ToolTelegramLogin starts a Telegram login or reads the state of one.
	ToolTelegramLogin = "telegram_login"
	// ToolTelegramDialogs lists the chats of the logged-in account.
	ToolTelegramDialogs = "telegram_dialogs"
	// ToolTelegramResolve turns a peer reference into the canonical chat.
	ToolTelegramResolve = "telegram_resolve"
	// ToolTelegramHistory reads the messages of one chat.
	ToolTelegramHistory = "telegram_history"
	// ToolTelegramSearch finds messages that contain a query.
	ToolTelegramSearch = "telegram_search"
	// ToolTelegramMarkRead marks a chat read up to a message. It changes what the owner sees, so it is a write tool.
	ToolTelegramMarkRead = "telegram_mark_read"
	// ToolTelegramDownloadMedia saves the media of one message to the owner's computer.
	ToolTelegramDownloadMedia = "telegram_download_media"
	// ToolTelegramSend sends a text message. It is a write: Messenger grants it first.
	ToolTelegramSend = "telegram_send"
	// ToolTelegramSendMedia sends a local file. It is a write.
	ToolTelegramSendMedia = "telegram_send_media"
	// ToolTelegramReply sends a text message as a reply. It is a write.
	ToolTelegramReply = "telegram_reply"
	// ToolTelegramForward copies messages from one chat to another. It is a write.
	ToolTelegramForward = "telegram_forward"
	// ToolTelegramReact sets an emoji reaction. It is a write.
	ToolTelegramReact = "telegram_react"
	// ToolTelegramEdit changes the text of a message the account sent. It is a write.
	ToolTelegramEdit = "telegram_edit"
	// ToolTelegramDelete deletes messages the account sent. It is a write.
	ToolTelegramDelete = "telegram_delete"
)

// ToolTelegramReadScope names the probe the host sends to the work core before it offers the Telegram tools to a Work attempt. It is not a tool of
// the catalogue: it is in no list of this file, changes nothing and never reaches a model.
const ToolTelegramReadScope = "telegram_read_scope"

// TelegramEffectFence is the attempt fence of a live turn's Telegram write: the first command of a turn has one attempt identity. The host reports the
// effect of a write under it, and Messenger's grant and Orchestrator's record carry it.
const TelegramEffectFence int64 = 1

// TelegramReadToolNames returns a fresh copy of the names of the Telegram tools that run on the host alone, in catalogue order.
func TelegramReadToolNames() []string {
	return []string{ToolTelegramStatus, ToolTelegramLogin, ToolTelegramDialogs, ToolTelegramResolve, ToolTelegramHistory, ToolTelegramSearch, ToolTelegramDownloadMedia}
}

// TelegramWriteToolNames returns a fresh copy of the names of the Telegram tools that change a chat and need Messenger's grant, in catalogue order.
func TelegramWriteToolNames() []string {
	return []string{ToolTelegramSend, ToolTelegramSendMedia, ToolTelegramReply, ToolTelegramForward, ToolTelegramReact, ToolTelegramMarkRead, ToolTelegramEdit, ToolTelegramDelete}
}

// TelegramToolNames returns a fresh copy of every Telegram tool name: the read side first, then the write side.
func TelegramToolNames() []string {
	return append(TelegramReadToolNames(), TelegramWriteToolNames()...)
}

// IsTelegramTool reports whether name is a Telegram tool of the catalogue.
func IsTelegramTool(name string) bool {
	return slices.Contains(TelegramReadToolNames(), name) || IsTelegramWriteTool(name)
}

// IsTelegramWriteTool reports whether name is a Telegram tool that changes a chat and needs Messenger's grant before it runs.
func IsTelegramWriteTool(name string) bool { return slices.Contains(TelegramWriteToolNames(), name) }

// TelegramWriteArgs are the arguments of the [ActRequest] that asks for the grant of one Telegram write. The host fills them from its own
// view of the call, never from the model's text: the target chat and the digest of the canonical arguments the grant is bound to. The
// message text never travels to Messenger.
type TelegramWriteArgs struct {
	// Peer is the chat reference the write targets.
	Peer string `json:"peer"`
	// ArgsDigest is the hex SHA-256 of the canonical arguments of the call.
	ArgsDigest string `json:"argsDigest"`
	// Text is the text the owner is shown in the mark of the write, optional: a host older than the text sends none. It is not part of
	// ArgsDigest, and Messenger keeps it only in the shown fields of the grant, clipped to 2000 runes.
	Text string `json:"text,omitempty"`
	// PeerTitle is the name of the chat as Telegram reads it (a title or a @username), optional: a host that could not read it sends none. It
	// is not part of ArgsDigest. Messenger shows it in the mark of the write, cleaned of non-printable characters and clipped to 200 runes, and
	// falls back to the title of the open assignment with the chat, then to Peer.
	PeerTitle string `json:"peer_title,omitempty"`
	// Card is what the owner is shown before the write, sent once Messenger answered [CodeTelegramNeedsPress]. It is not part of ArgsDigest.
	Card *TelegramCard `json:"card,omitempty"`
}

// CodeTelegramNeedsPress refuses a write of a session that has read another person's words until the call carries its card: the owner decides
// with one press (D-227 item 4).
const CodeTelegramNeedsPress = "telegram_needs_press"

// TelegramCard is a Telegram write as the host reads it from Telegram and from its own disk, never from the model's account of it. The host does
// exactly this after the press.
type TelegramCard struct {
	// PeerRef is the canonical chat, PeerName its public @username and PeerKind user, group or channel.
	PeerRef  string `json:"peerRef"`
	PeerName string `json:"peerName,omitempty"`
	PeerKind string `json:"peerKind,omitempty"`
	// Text is the whole text of the message, of the change or of the caption.
	Text string `json:"text,omitempty"`
	// Messages are the messages the write is about, at most [MaxTelegramCardMessages]; MessageCount is how many there are.
	Messages     []TelegramCardMessage `json:"messages,omitempty"`
	MessageCount int                   `json:"messageCount,omitempty"`
	FileName     string                `json:"fileName,omitempty"`
	FilePath     string                `json:"filePath,omitempty"`
	FileSize     int64                 `json:"fileSize,omitempty"`
	// Revoke deletes the messages for the other side too.
	Revoke bool `json:"revoke,omitempty"`
}

// TelegramCardMessage is a message of Telegram a card quotes.
type TelegramCardMessage struct {
	From  string `json:"from,omitempty"`
	Text  string `json:"text,omitempty"`
	Media string `json:"media,omitempty"`
	// Links are the addresses hidden under words of the text.
	Links []string `json:"links,omitempty"`
}

// MaxTelegramCardMessages bounds the messages a card quotes and MaxTelegramCardLinks the hidden addresses of one.
const (
	MaxTelegramCardMessages = 4
	MaxTelegramCardLinks    = 50
)

// Valid reports whether the card fits what the tool does and Messenger can keep it whole.
func (c TelegramCard) Valid(tool string) bool {
	if c.PeerRef == "" || len(c.PeerRef) > 64 || utf8.RuneCountInString(c.Text) > telegramMaxText || strings.ContainsRune(c.Text, 0) ||
		len(c.Messages) > MaxTelegramCardMessages || c.MessageCount < len(c.Messages) {
		return false
	}
	for _, m := range c.Messages {
		if len(m.Links) > MaxTelegramCardLinks {
			return false
		}
	}
	switch tool {
	case ToolTelegramSend, ToolTelegramReply:
		return c.Text != ""
	case ToolTelegramSendMedia:
		return c.FileName != "" && c.FilePath != ""
	case ToolTelegramEdit:
		return c.Text != "" && len(c.Messages) == 1
	case ToolTelegramForward:
		return len(c.Messages) > 0 && len(c.Messages) == c.MessageCount
	case ToolTelegramDelete:
		return len(c.Messages) > 0
	}
	return false
}

// TelegramNeedsPress reports the writes that carry words, a file or a loss to another person. A reaction and a read mark do not: they hold no
// text and are taken back.
func TelegramNeedsPress(tool string) bool {
	switch tool {
	case ToolTelegramSend, ToolTelegramReply, ToolTelegramSendMedia, ToolTelegramForward, ToolTelegramEdit, ToolTelegramDelete:
		return true
	}
	return false
}

// TelegramGrantRequest is what Messenger's store records for one Telegram write once the owner's authority is proved: the scope of the
// turn, the action key that makes the grant idempotent, and the digest of the arguments the grant is bound to. The turn's first input is the
// task the grant is recorded under and the attempt identity of its report (fence 1).
type TelegramGrantRequest struct {
	// OwnerID, ConversationID and AgentID are the pair the write is made for.
	OwnerID, ConversationID, AgentID string
	// TaskID is the first input of the turn; it names the grant's task, job and attempt.
	TaskID string
	// HostID and WorkerGeneration are the personal worker the input was frozen for.
	HostID           string
	WorkerGeneration int64
	// TurnID is the host's turn that makes the call.
	TurnID string
	// ActionKey is the key of the call; a repeat of the same key returns the same grant.
	ActionKey string
	// ArgsDigest is the digest of the canonical arguments the host bound to the call.
	ArgsDigest string
	// ShownPeer, ShownText and ShownAction are what the owner is shown of the write once it is confirmed. They are outside the request digest,
	// so a grant replays under the same digest whatever it shows.
	ShownPeer   string `json:"-"`
	ShownText   string `json:"-"`
	ShownAction string `json:"-"`
}

// TelegramGrant is what an applied [ActReceipt] of a Telegram write tool carries: the grant, the key and fence of its effect, and the
// Telegram random id of the call.
type TelegramGrant struct {
	// GrantID names the one-time grant of the write.
	GrantID string
	// EffectKey is the logical key of the effect the grant covers.
	EffectKey string
	// EffectFence is the fence the report of the effect must match.
	EffectFence int64
	// RandomID is the Telegram random id of the call; it is never zero.
	RandomID int64
}

// Grant returns the Telegram grant of a receipt and whether the receipt carries a complete one.
func (r ActReceipt) Grant() (TelegramGrant, bool) {
	g := TelegramGrant{GrantID: r.TelegramGrantID, EffectKey: r.TelegramEffectKey, EffectFence: r.TelegramEffectFence, RandomID: r.TelegramRandomID}
	return g, g.GrantID != "" && g.EffectKey != "" && g.EffectFence >= 1 && g.RandomID > 0
}
