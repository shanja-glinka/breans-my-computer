package orchestration

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type telegramNoFloodRetryKey struct{}

// WithoutTelegramFloodRetry marks ctx so that a call made with it is not repeated after a short flood wait: the flood refusal is returned at
// once. A read of a run of a Telegram dialog uses it, so no request starts after the check that admitted the read (D-194 item 2).
func WithoutTelegramFloodRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, telegramNoFloodRetryKey{}, true)
}

// TelegramFloodRetryAllowed reports whether a call made with ctx may be repeated after a short flood wait.
func TelegramFloodRetryAllowed(ctx context.Context) bool {
	no, _ := ctx.Value(telegramNoFloodRetryKey{}).(bool)
	return !no
}

// Sentinel errors of the Telegram port. Callers match them with errors.Is; the host adapter wraps them.
var (
	// ErrTelegramNotConfigured means this build carries no Telegram application key (api_id and api_hash).
	ErrTelegramNotConfigured = errors.New("telegram is not configured in this build")
	// ErrTelegramNotLoggedIn means the host holds no authorized Telegram session.
	ErrTelegramNotLoggedIn = errors.New("telegram is not logged in")
	// ErrTelegramAlreadyLoggedIn means a login was asked while the host is already authorized.
	ErrTelegramAlreadyLoggedIn = errors.New("telegram is already logged in")
	// ErrTelegramLoginUnknown means the login id is not known to the host or was dropped after it ended.
	ErrTelegramLoginUnknown = errors.New("unknown telegram login")
	// ErrTelegramLoginNotWaiting means a password was offered to a login that does not wait for one.
	ErrTelegramLoginNotWaiting = errors.New("telegram login does not wait for a password")
	// ErrTelegramPeerNotFound means the peer reference matches no chat, channel or user the session can reach.
	ErrTelegramPeerNotFound = errors.New("telegram peer not found")
	// ErrTelegramMessageNotFound means the message id is not in the peer's history.
	ErrTelegramMessageNotFound = errors.New("telegram message not found")
	// ErrTelegramForbidden means Telegram refuses the action in that chat for this account.
	ErrTelegramForbidden = errors.New("telegram action forbidden in this chat")
	// ErrTelegramDuplicate means Telegram already has a message with this random id, so the earlier send went through.
	ErrTelegramDuplicate = errors.New("telegram message with this random id was already sent")
	// ErrTelegramNoReceipt means Telegram accepted a send but its answer carried no message id for it.
	ErrTelegramNoReceipt = errors.New("telegram send returned no message id")
	// ErrTelegramFloodWait means Telegram asks to wait before the next call; TelegramFloodWaitError carries the seconds.
	ErrTelegramFloodWait = errors.New("telegram flood wait")
	// ErrTelegramNotSent wraps a failure of a write met before its call to Telegram, so nothing was sent.
	ErrTelegramNotSent = errors.New("telegram: nothing was sent")
	// ErrTelegramInvalidInput means a request misses a required field or holds a malformed reference.
	ErrTelegramInvalidInput = errors.New("invalid telegram request")
	// ErrTelegramTooLarge means a file is over the size cap of the host.
	ErrTelegramTooLarge = errors.New("telegram file is too large")
	// ErrTelegramNoMedia means the message carries no downloadable media.
	ErrTelegramNoMedia = errors.New("telegram message has no downloadable media")
	// ErrTelegramUnavailable means the connection to Telegram is not up or stopped.
	ErrTelegramUnavailable = errors.New("telegram is unavailable")
	// ErrTelegramRPC means Telegram refused a call with an error this port does not name.
	ErrTelegramRPC = errors.New("telegram call failed")
	// ErrTelegramClosed means the client was closed by its owner.
	ErrTelegramClosed = errors.New("telegram client is closed")
)

// TelegramFloodWaitError reports that Telegram asks the client to wait Seconds before the next call.
type TelegramFloodWaitError struct {
	// Seconds is the number of seconds Telegram asked to wait.
	Seconds int
}

// Error describes the wait in seconds.
func (e *TelegramFloodWaitError) Error() string {
	return fmt.Sprintf("telegram flood wait: retry after %d seconds", e.Seconds)
}

// Is reports that a flood wait matches ErrTelegramFloodWait.
func (e *TelegramFloodWaitError) Is(target error) bool {
	return target == ErrTelegramFloodWait
}

// TelegramPeerKind is the kind of a Telegram peer as Breans reports it.
type TelegramPeerKind string

const (
	// TelegramPeerUser is a private chat with a user or a bot.
	TelegramPeerUser TelegramPeerKind = "user"
	// TelegramPeerGroup is a basic group or a supergroup.
	TelegramPeerGroup TelegramPeerKind = "group"
	// TelegramPeerChannel is a broadcast channel.
	TelegramPeerChannel TelegramPeerKind = "channel"
)

// TelegramLoginPhase is the state of a QR login as the host reports it.
type TelegramLoginPhase string

const (
	// TelegramLoginWaitingScan means the QR code is shown and waits to be scanned.
	TelegramLoginWaitingScan TelegramLoginPhase = "waiting_scan"
	// TelegramLoginPasswordNeeded means the account has two-step verification and waits for its password.
	TelegramLoginPasswordNeeded TelegramLoginPhase = "password_needed"
	// TelegramLoginDone means the session is authorized.
	TelegramLoginDone TelegramLoginPhase = "done"
	// TelegramLoginFailed means the login ended with an error; TelegramLoginState.Error names it.
	TelegramLoginFailed TelegramLoginPhase = "failed"
	// TelegramLoginExpired means the login window ended before the code was accepted.
	TelegramLoginExpired TelegramLoginPhase = "expired"
)

// TelegramStatus reports whether the host has Telegram configured and logged in.
type TelegramStatus struct {
	// Configured is true when the build carries the application key.
	Configured bool
	// LoggedIn is true when the session is authorized.
	LoggedIn bool
	// Self is the logged-in account; it is zero when LoggedIn is false.
	Self TelegramPeer
}

// TelegramPeer identifies a chat, a channel or a user.
type TelegramPeer struct {
	// Ref is the canonical reference: "user:<id>", "chat:<id>" or "channel:<id>".
	Ref string
	// Kind is the kind of the peer.
	Kind TelegramPeerKind
	// ID is the Telegram id of the peer without any prefix.
	ID int64
	// Title is the name of the chat or channel, or the name of the user.
	Title string
	// Username is the public @username without the sign, or empty when there is none.
	Username string
	// Self is true for the logged-in account itself: its chat is the owner's own Saved Messages, never a correspondent.
	Self bool
}

// TelegramPasswordTTL is how long a QR login waits for the cloud password once Telegram asks for it. It is counted from that moment, not from
// the start of the login: an owner who scanned in the last seconds of the scan window still has the whole time to find and type the password
// (IMPL-084 9.12, live check). The pushes of a login last as long as its scan window and this together.
const TelegramPasswordTTL = 10 * time.Minute

// TelegramLoginState is a snapshot of a QR login.
type TelegramLoginState struct {
	// State is the phase of the login.
	State TelegramLoginPhase
	// TokenURL is the tg://login link of the QR code; it is set only while the phase is waiting_scan.
	// It lives in memory only and must never be logged or stored.
	TokenURL string
	// Expires is when the current QR code stops working.
	Expires time.Time
	// PasswordHint is the hint the account set for its two-step password, when the phase is password_needed.
	PasswordHint string
	// Error names the reason of a failed or expired login, such as a Telegram error type. It carries no secret.
	Error string
}

// TelegramDialogQuery selects one page of the account's dialogs.
type TelegramDialogQuery struct {
	// Limit is the page size; zero means the default of 20 and the maximum is 100.
	Limit int
	// Kinds keeps only these kinds of peers; an empty list keeps the personal chats (users) only, and groups and channels are listed when named.
	Kinds []TelegramPeerKind
	// OffsetToken continues from the NextOffsetToken of the previous page; empty starts at the top.
	OffsetToken string
	// Archived lists the archive (folder 1) instead of the main list. Telegram keeps archived chats out of the main list, and a new person's
	// chat lands there when the account archives new chats.
	Archived bool
}

// TelegramDialog is one chat in the dialog list.
type TelegramDialog struct {
	// Peer is the chat.
	Peer TelegramPeer
	// TopMessageID is the id of the newest message in the chat.
	TopMessageID int
	// TopMessageDate is the send time of that message, zero when Telegram did not return it.
	TopMessageDate time.Time
	// UnreadCount is the number of unread messages in the chat.
	UnreadCount int
	// Archived is true for a chat of the archive.
	Archived bool
}

// TelegramDialogPage is one page of dialogs.
type TelegramDialogPage struct {
	// Dialogs are the chats of this page, newest first.
	Dialogs []TelegramDialog
	// NextOffsetToken continues the listing; it is empty when there are no more dialogs.
	NextOffsetToken string
}

// TelegramHistoryQuery selects messages of one chat.
type TelegramHistoryQuery struct {
	// Limit is the number of messages; zero means the default of 20 and the maximum is 100.
	Limit int
	// BeforeID, when set, returns messages older than this id.
	BeforeID int
	// AfterID, when set, returns messages newer than this id. BeforeID and AfterID are not set together.
	AfterID int
}

// TelegramMessage is one message as Breans reads it.
type TelegramMessage struct {
	// ID is the message id in its chat.
	ID int
	// PeerRef is the canonical reference of the chat the message is in.
	PeerRef string
	// FromRef is the canonical reference of the sender, empty when Telegram hides it.
	FromRef string
	// FromName is the display name of the sender.
	FromName string
	// Date is the send time of the message.
	Date time.Time
	// Text is the text of the message; it is empty for media without a caption.
	Text string
	// ReplyToID is the id of the message this one replies to, zero when it is not a reply.
	ReplyToID int
	// MediaKind names the attached media, such as photo or document; it is empty for text.
	MediaKind string
	// Outgoing is true when the account sent the message.
	Outgoing bool
	// Links are the addresses hidden under words of the text.
	Links []string
	// Version changes with every edit of the message.
	Version string
}

// TelegramSend is a text message to send.
type TelegramSend struct {
	// Peer is the target reference: "@username", "user:<id>", "chat:<id>", "channel:<id>" or "me".
	Peer string
	// Text is the message text; it must not be empty.
	Text string
	// ReplyToID, when set, makes the message a reply to this message id.
	ReplyToID int
	// RandomID is chosen by the caller so that a retry of the same action is deduplicated by Telegram. It must not be zero.
	RandomID int64
	// SilentNo sends the message without a notification sound.
	SilentNo bool
}

// TelegramSent is the receipt of a message Telegram accepted.
type TelegramSent struct {
	// MessageID is the id Telegram gave the message.
	MessageID int
	// Date is the send time Telegram reported.
	Date time.Time
	// PeerRef is the canonical reference of the chat the message went to.
	PeerRef string
}

// TelegramSendMedia is a file to send with an optional caption.
type TelegramSendMedia struct {
	// Peer is the target reference, as in TelegramSend.
	Peer string
	// Path is the local file to upload; it must be a regular file.
	Path string
	// Caption is the text attached to the file; it may be empty.
	Caption string
	// ReplyToID, when set, makes the message a reply to this message id.
	ReplyToID int
	// RandomID is chosen by the caller for deduplication, as in TelegramSend. It must not be zero.
	RandomID int64
}

// TelegramForward copies messages from one chat to another.
type TelegramForward struct {
	// FromPeer is the chat the messages come from.
	FromPeer string
	// MessageIDs are the ids of the messages to forward, at most 100.
	MessageIDs []int
	// ToPeer is the chat the copies go to.
	ToPeer string
	// RandomIDs holds one caller-chosen random id per message, in the same order as MessageIDs. None may be zero.
	RandomIDs []int64
}

// TelegramClient is the Telegram capability of the host: one session, one connection, tools for the agents.
// Peer references are "@username", "user:<id>", "chat:<id>", "channel:<id>" or "me".
type TelegramClient interface {
	// Status reports whether Telegram is configured and whether the session is logged in.
	Status(ctx context.Context) (TelegramStatus, error)
	// StartQRLogin starts a QR login and returns its id; the QR code is read with LoginState.
	StartQRLogin(ctx context.Context) (string, error)
	// LoginState returns the current snapshot of a QR login.
	LoginState(loginID string) (TelegramLoginState, error)
	// SubmitPassword gives the two-step password to a login that waits for it.
	SubmitPassword(ctx context.Context, loginID, password string) error
	// CancelLogin ends a login that is still running; it does nothing for a login that already ended.
	CancelLogin(loginID string)
	// Logout ends the session with Telegram and removes its stored key.
	Logout(ctx context.Context) error
	// Dialogs returns one page of the account's chats.
	Dialogs(ctx context.Context, q TelegramDialogQuery) (TelegramDialogPage, error)
	// Resolve turns a reference into a canonical peer and caches its access data.
	Resolve(ctx context.Context, ref string) (TelegramPeer, error)
	// History returns messages of one chat, newest first.
	History(ctx context.Context, peerRef string, q TelegramHistoryQuery) ([]TelegramMessage, error)
	// Messages returns the named messages of one chat in the order of ids; a missing one is ErrTelegramMessageNotFound.
	Messages(ctx context.Context, peerRef string, ids []int) ([]TelegramMessage, error)
	// Search finds messages containing query in one chat, or in the personal chats when peerRef is empty; a group or a channel is searched when named.
	Search(ctx context.Context, peerRef, query string, limit int) ([]TelegramMessage, error)
	// Send sends a text message and returns its receipt.
	Send(ctx context.Context, s TelegramSend) (TelegramSent, error)
	// SendMedia uploads a file and sends it; it returns its receipt.
	SendMedia(ctx context.Context, m TelegramSendMedia) (TelegramSent, error)
	// Forward copies messages to another chat and returns one receipt per message.
	Forward(ctx context.Context, f TelegramForward) ([]TelegramSent, error)
	// React sets an emoji reaction on a message; an empty emoji removes the reaction.
	React(ctx context.Context, peerRef string, msgID int, emoji string) error
	// MarkRead marks the chat read up to maxID.
	MarkRead(ctx context.Context, peerRef string, maxID int) error
	// Edit replaces the text of a message sent by the account.
	Edit(ctx context.Context, peerRef string, msgID int, text string) error
	// Delete removes messages; revoke also removes them for the other side where Telegram allows it.
	Delete(ctx context.Context, peerRef string, msgIDs []int, revoke bool) error
	// DownloadMedia saves the media of a message to the host and returns the local path.
	DownloadMedia(ctx context.Context, peerRef string, msgID int) (string, error)
}
