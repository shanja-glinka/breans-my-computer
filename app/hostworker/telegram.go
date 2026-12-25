package hostworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// telegramNotConfiguredText is the answer of every Telegram tool while this build carries no Telegram application key.
const telegramNotConfiguredText = "telegram is not configured in this build of Breans — My Computer"

// telegramOtherAccountText answers a call of a run of a Telegram dialog while the computer is not logged into the account that watches
// its chat: the same chat reference would name another person's chat there.
var errTelegramOtherAccount = &ports.TelegramWriteRefused{Code: "other_account", Message: telegramOtherAccountText}

// telegramOtherAccountText explains the refusal of a call bound to another account.
const telegramOtherAccountText = "telegram on this computer is not logged into the account of this correspondence, so nothing was read or sent. Tell the owner: log Telegram back into that account in Breans — My Computer, or give the correspondence again"

// telegramUntilPassedText answers a call of a run of a Telegram dialog at or after the time limit of the correspondence.
const telegramUntilPassedText = "the time limit the owner set for this correspondence has passed, so nothing was read or sent. Finish the assignment and tell the owner how it went"

// errTelegramUntilPassed refuses a write whose time limit passed while it waited: nothing was sent.
var errTelegramUntilPassed = &ports.TelegramWriteRefused{Code: "until_passed", Message: telegramUntilPassedText}

// telegramWritesOffText is the answer of a Telegram write tool while no write gate is wired.
const telegramWritesOffText = "telegram writes are not available here"

// telegramMessageTextMax caps the text of one message the model reads, in characters.
const telegramMessageTextMax = 4000

// telegramTextMax is the longest text of a Telegram message, in characters, as the tool schemas state it.
const telegramTextMax = 4096

// telegramBatchMax is the largest number of message ids or page size one call names, as the tool schemas state it.
const telegramBatchMax = 100

// telegramReportTimeout bounds the report of a write receipt to the gate, which runs even when the call itself was cancelled.
const telegramReportTimeout = 10 * time.Second

// telegramLabelMax bounds the name of a chat in a receipt, the bound the work core holds the name to.
const telegramLabelMax = 64

// telegramLabelTimeout bounds the one lookup of the name of a chat for a receipt; a lookup that fails or takes longer leaves the receipt without a name.
const telegramLabelTimeout = 5 * time.Second

// telegramPeerMax bounds a peer reference, in bytes.
const telegramPeerMax = 256

// errTelegramPartialSend means a multi-message call sent some messages and then failed: its outcome is unknown.
var errTelegramPartialSend = errors.New("telegram sent some messages of the call before it failed")

// TelegramTools answers the Telegram tool calls of an agent on this computer. The read tools run over the host's Telegram client;
// the write tools are authorized through the write gate, sent once with the grant's random id and reported to the gate.
type TelegramTools struct {
	client ports.TelegramClient
	gate   ports.TelegramWriteGate
	// pusher pushes the state of the QR logins a login tool starts; nil pushes nothing.
	pusher *TelegramLoginPusher
	// limiter is the send-rate bucket of the account of this host; every copy of the service shares it, so the live loop and the Work attempts
	// draw from one bucket. Nil limits nothing.
	limiter *telegramSendLimiter
	// agent is the name the signature of a send carries; empty signs as the agent of Breans without a name.
	agent string
	// account is the Telegram account the calls must run under, 0 for any: a run of a Telegram dialog of an assignment is bound to the
	// account that watches its chat (D-194 item 2).
	account int64
	// readCheck runs before every read tool; a Work attempt asks its work core again whether it may still read (IMPL-084 phase 7 A13). Nil checks nothing.
	readCheck func(context.Context) error
	// readWindow, when set, runs before every read tool after readCheck: an error refuses the read, and the context it gives bounds the read
	// and its repeat after a flood wait (a run of a Telegram dialog, see TelegramWatcher.ReadContext). Nil bounds nothing.
	readWindow func(context.Context) (context.Context, context.CancelFunc, error)
	// until is the time limit of the correspondence a run of a Telegram dialog serves: no read starts and nothing is sent at or after it, checked
	// after the waits on Telegram that come before (D-194 item 2). Nil has none.
	until *time.Time
	now   func() time.Time
}

var _ ports.TelegramToolService = (*TelegramTools)(nil)

// NewTelegramTools builds the Telegram tool service. A nil client answers every tool with the not-configured text, and a nil gate
// refuses every write tool until a gate is wired.
func NewTelegramTools(client ports.TelegramClient, gate ports.TelegramWriteGate) *TelegramTools {
	return &TelegramTools{client: client, gate: gate, limiter: telegramLimiterOf(client)}
}

// WithGate returns a service over the same Telegram client whose writes are authorized through gate. A Work attempt takes its own gate, which
// knows the binding of the attempt, so the one client of the host serves every gate. A nil service stays nil.
func (t *TelegramTools) WithGate(gate ports.TelegramWriteGate) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.gate = gate
	return &c
}

// WithAgent returns a service over the same client, gate and send bucket whose sends are signed with the name of the agent that makes the call.
// The name is the agent's own, never taken from the model's arguments. A nil service stays nil.
func (t *TelegramTools) WithAgent(name string) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.agent = name
	return &c
}

// WithAccount returns a service over the same client, gate and send bucket that serves a call only while the computer is logged into
// the Telegram account id; 0 serves any. A nil service stays nil.
func (t *TelegramTools) WithAccount(id int64) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.account = id
	return &c
}

// WithReadWindow returns a service over the same client, gate and send bucket whose read tools run in the context window gives; an error of
// window is the answer of the read. A nil service stays nil.
func (t *TelegramTools) WithReadWindow(window func(context.Context) (context.Context, context.CancelFunc, error)) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.readWindow = window
	return &c
}

// WithUntil returns a service over the same client, gate and send bucket that starts no read and sends nothing at or after until, as now tells
// the time; a nil until has no limit. A nil service stays nil.
func (t *TelegramTools) WithUntil(until *time.Time, now func() time.Time) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.until, c.now = until, now
	return &c
}

// untilContext bounds ctx by the time limit of the correspondence; without a limit it is ctx itself.
func (t *TelegramTools) untilContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if t.until == nil {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, *t.until)
}

// pastUntil reports whether the time limit of the correspondence has passed.
func (t *TelegramTools) pastUntil() bool {
	return t.until != nil && t.now != nil && !t.now().Before(*t.until)
}

// WithReadCheck returns a service over the same client, gate and send bucket whose read tools first run check; a refusal of check is the answer
// of the read. A nil service stays nil.
func (t *TelegramTools) WithReadCheck(check func(context.Context) error) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.readCheck = check
	return &c
}

// WithLoginPusher returns a service over the same client and gate whose QR logins are pushed by pusher. A nil service stays nil.
func (t *TelegramTools) WithLoginPusher(pusher *TelegramLoginPusher) *TelegramTools {
	if t == nil {
		return nil
	}
	c := *t
	c.pusher = pusher
	return &c
}

// Call runs one Telegram tool for an agent. scope names the turn or the attempt the call belongs to, and args is the raw arguments object.
// A write's action key is scope, tool and the digest of the canonical arguments (see telegramWriteIdentity): an identical write repeated in
// the same scope gets the same key, the same grant and the same random id, so Telegram dedupes it. The returned text is compact JSON for the
// model. An error is a refusal or a failure the model reads too; it never carries a token, a password or the api hash.
func (t *TelegramTools) Call(ctx context.Context, tool, scope string, args json.RawMessage) (string, error) {
	spec, ok := ports.TelegramToolSpecOf(tool)
	if !ok {
		return "", fmt.Errorf("unknown telegram tool %q", tool)
	}
	if t == nil || t.client == nil {
		return "", errors.New(telegramNotConfiguredText)
	}
	st, err := t.client.Status(ctx)
	if err != nil {
		if errors.Is(err, ports.ErrTelegramNotConfigured) {
			return "", errors.New(telegramNotConfiguredText)
		}
		return "", err
	}
	if !st.Configured {
		return "", errors.New(telegramNotConfiguredText)
	}
	if t.account != 0 && (!st.LoggedIn || telegramAccountOf(st.Self.Ref) != t.account) {
		return "", errors.New(telegramOtherAccountText)
	}
	if t.pastUntil() {
		return "", errors.New(telegramUntilPassedText)
	}
	if t.until != nil && !spec.Write {
		// The limit bounds a read itself and its repeat after a flood wait, not only its start; a write is bounded in authorized, around its
		// run only, so its grant is still taken and closed.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, *t.until)
		defer cancel()
	}
	// The status names the account too, so it asks the Work read check like every read (IMPL-084 phase 7 R3-05).
	if !spec.Write && t.readCheck != nil {
		if err := t.readCheck(ctx); err != nil {
			return "", err
		}
	}
	if !spec.Write && t.readWindow != nil {
		read, cancel, err := t.readWindow(ctx)
		if err != nil {
			return "", err
		}
		defer cancel()
		ctx = read
	}
	if tool == ports.TelegramToolStatus {
		return telegramJSON(telegramStatusView{Configured: st.Configured, LoggedIn: st.LoggedIn, Self: telegramPeerViewOf(st.Self, st.LoggedIn)}), nil
	}
	if spec.Write {
		if t.gate == nil {
			return "", errors.New(telegramWritesOffText)
		}
		if !st.LoggedIn {
			return "", ports.ErrTelegramNotLoggedIn
		}
		key, digest, err := telegramWriteIdentity(scope, tool, args)
		if err != nil {
			return "", err
		}
		return t.write(ctx, tool, key, digest, args)
	}
	out, err := t.read(ctx, st, tool, args)
	if err != nil {
		return "", err
	}
	return telegramJSON(out), nil
}

// Account returns the Telegram account the computer is logged into, 0 when none or when it cannot tell. A nil service has none.
func (t *TelegramTools) Account(ctx context.Context) int64 {
	if t == nil || t.client == nil {
		return 0
	}
	st, err := t.client.Status(ctx)
	if err != nil || !st.LoggedIn {
		return 0
	}
	return telegramAccountOf(st.Self.Ref)
}

// sameAccount checks, right before a write goes out, that the computer is still logged into the account the calls are bound to; nil when
// they are bound to none. The write waited for the send bucket and the grant, so a login into another account meanwhile stops it here.
func (t *TelegramTools) sameAccount(ctx context.Context) error {
	if t.account == 0 {
		return nil
	}
	st, err := t.client.Status(ctx)
	if err != nil || !st.LoggedIn || telegramAccountOf(st.Self.Ref) != t.account {
		return errTelegramOtherAccount
	}
	return nil
}

// OfferedTools returns the Telegram tools a turn may be offered: the read tools, and the write tools only while a write gate is wired.
// A nil service offers none.
func (t *TelegramTools) OfferedTools() []string {
	if t == nil {
		return nil
	}
	if t.gate == nil {
		return ports.TelegramReadToolNames()
	}
	return ports.TelegramToolNames()
}

// read runs one read-side tool and returns the value the model reads. No read tool changes a chat: marking a chat read is a write.
func (t *TelegramTools) read(ctx context.Context, st ports.TelegramStatus, tool string, args json.RawMessage) (any, error) {
	switch tool {
	case ports.TelegramToolLogin:
		var in telegramLoginArgs
		if err := telegramDecode(args, &in); err != nil {
			return nil, err
		}
		return t.login(ctx, st, in)
	case ports.TelegramToolDialogs:
		var in telegramDialogsArgs
		if err := telegramDecode(args, &in); err != nil {
			return nil, err
		}
		return t.dialogs(ctx, in)
	case ports.TelegramToolResolve:
		var in telegramPeerArgs
		if err := telegramDecode(args, &in); err != nil {
			return nil, err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return nil, err
		}
		peer, err := t.client.Resolve(ctx, in.Peer)
		if err != nil {
			return nil, err
		}
		return telegramPeerViewOf(peer, true), nil
	case ports.TelegramToolHistory:
		var in telegramHistoryArgs
		if err := telegramDecode(args, &in); err != nil {
			return nil, err
		}
		return t.history(ctx, in)
	case ports.TelegramToolSearch:
		var in telegramSearchArgs
		if err := telegramDecode(args, &in); err != nil {
			return nil, err
		}
		return t.search(ctx, in)
	case ports.TelegramToolDownloadMedia:
		var in telegramMediaArgs
		if err := telegramDecode(args, &in); err != nil {
			return nil, err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return nil, err
		}
		if err := telegramCheckIDs([]int{in.MessageID}); err != nil {
			return nil, err
		}
		path, err := t.client.DownloadMedia(ctx, in.Peer, in.MessageID)
		if err != nil {
			return nil, err
		}
		return telegramPathView{Path: path}, nil
	}
	return nil, fmt.Errorf("unknown telegram read tool %q", tool)
}

// login starts a QR login, or reads the state of the login whose id the model names. It never returns the token link of the QR code.
func (t *TelegramTools) login(ctx context.Context, st ports.TelegramStatus, in telegramLoginArgs) (any, error) {
	started := false
	if in.LoginID == "" {
		if st.LoggedIn {
			return telegramLoginView{LoggedIn: true, State: string(ports.TelegramLoginDone)}, nil
		}
		id, err := t.client.StartQRLogin(ctx)
		if err != nil {
			return nil, err
		}
		in.LoginID = id
		t.pusher.Start(id)
		started = true
	}
	state, err := t.client.LoginState(in.LoginID)
	if err != nil {
		return nil, err
	}
	view := telegramLoginView{LoginID: in.LoginID, State: string(state.State), Error: state.Error}
	if started {
		view.Next = telegramLoginNext
	}
	if !state.Expires.IsZero() {
		view.ExpiresAt = state.Expires.UTC().Format(time.RFC3339)
	}
	return view, nil
}

// dialogs returns one page of the chats of the account: the personal chats, unless the call names the kinds it wants.
func (t *TelegramTools) dialogs(ctx context.Context, in telegramDialogsArgs) (any, error) {
	if err := telegramCheckLimit(in.Limit); err != nil {
		return nil, err
	}
	kinds := make([]ports.TelegramPeerKind, 0, len(in.Kinds))
	for _, name := range in.Kinds {
		kind := ports.TelegramPeerKind(name)
		if kind != ports.TelegramPeerUser && kind != ports.TelegramPeerGroup && kind != ports.TelegramPeerChannel {
			return nil, fmt.Errorf("%w: unknown chat kind %q", ports.ErrTelegramInvalidInput, name)
		}
		kinds = append(kinds, kind)
	}
	if len(kinds) == 0 {
		// The owner's personal chats are what an agent reads by default; a group or a channel is listed only when the call names it (D-191 item 5).
		kinds = append(kinds, ports.TelegramPeerUser)
	}
	page, err := t.client.Dialogs(ctx, ports.TelegramDialogQuery{Limit: in.Limit, Kinds: kinds, OffsetToken: in.OffsetToken, Archived: in.Archived})
	if err != nil {
		return nil, err
	}
	if !in.Archived && in.OffsetToken == "" {
		// The first page of the main list also shows the newest archived chats: a new person's chat lands in the archive when the account
		// archives new chats, and the owner expects the agent to see who wrote. The rest of the archive is paged with archived=true.
		archive, err := t.client.Dialogs(ctx, ports.TelegramDialogQuery{Limit: in.Limit, Kinds: kinds, Archived: true})
		if err != nil {
			return nil, err
		}
		page.Dialogs = mergeDialogs(page.Dialogs, archive.Dialogs)
	}
	view := telegramDialogsView{NextOffsetToken: page.NextOffsetToken, Dialogs: make([]telegramDialogView, 0, len(page.Dialogs))}
	for _, d := range page.Dialogs {
		item := telegramDialogView{Peer: telegramPeerViewOf(d.Peer, true), TopMessageID: d.TopMessageID, Unread: d.UnreadCount, Archived: d.Archived}
		if !d.TopMessageDate.IsZero() {
			item.TopMessageDate = d.TopMessageDate.UTC().Format(time.RFC3339)
		}
		view.Dialogs = append(view.Dialogs, item)
	}
	return view, nil
}

// history returns messages of one chat, newest first.
func (t *TelegramTools) history(ctx context.Context, in telegramHistoryArgs) (any, error) {
	if err := telegramCheckPeer(in.Peer); err != nil {
		return nil, err
	}
	if err := telegramCheckLimit(in.Limit); err != nil {
		return nil, err
	}
	if in.BeforeID < 0 || in.AfterID < 0 || (in.BeforeID > 0 && in.AfterID > 0) {
		return nil, fmt.Errorf("%w: before_id and after_id are positive ids and never set together", ports.ErrTelegramInvalidInput)
	}
	list, err := t.client.History(ctx, in.Peer, ports.TelegramHistoryQuery{Limit: in.Limit, BeforeID: in.BeforeID, AfterID: in.AfterID})
	if err != nil {
		return nil, err
	}
	return telegramMessagesView{Messages: telegramMessageViews(list)}, nil
}

// search finds messages that contain the query, in one chat or in every chat.
func (t *TelegramTools) search(ctx context.Context, in telegramSearchArgs) (any, error) {
	if in.Peer != "" {
		if err := telegramCheckPeer(in.Peer); err != nil {
			return nil, err
		}
	}
	if in.Query == "" {
		return nil, fmt.Errorf("%w: query is required", ports.ErrTelegramInvalidInput)
	}
	if err := telegramCheckLimit(in.Limit); err != nil {
		return nil, err
	}
	list, err := t.client.Search(ctx, in.Peer, in.Query, in.Limit)
	if err != nil {
		return nil, err
	}
	return telegramMessagesView{Messages: telegramMessageViews(list)}, nil
}

// write runs one write tool: it validates the arguments, asks the gate for a grant, sends once and reports the receipt.
func (t *TelegramTools) write(ctx context.Context, tool, actionKey, digest string, args json.RawMessage) (string, error) {
	switch tool {
	case ports.TelegramToolSend:
		var in telegramSendArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if err := telegramCheckText(in.Text); err != nil {
			return "", err
		}
		if in.ReplyToID != 0 {
			if err := telegramCheckIDs([]int{in.ReplyToID}); err != nil {
				return "", err
			}
		}
		text, err := t.signed(in.Text, in.Sign)
		if err != nil {
			return "", err
		}
		return t.authorized(ctx, tool, actionKey, in.Peer, "send to "+in.Peer+": "+telegramClip(in.Text), text, digest, 1, func(ctx context.Context, g ports.TelegramWriteGrant) ([]int, string, error) {
			sent, err := t.client.Send(ctx, ports.TelegramSend{Peer: in.Peer, Text: text, ReplyToID: in.ReplyToID, RandomID: g.RandomID, SilentNo: in.Silent})
			if err != nil {
				return nil, "", err
			}
			return []int{sent.MessageID}, sent.PeerRef, nil
		})
	case ports.TelegramToolReply:
		var in telegramReplyArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if err := telegramCheckText(in.Text); err != nil {
			return "", err
		}
		if err := telegramCheckIDs([]int{in.ReplyToID}); err != nil {
			return "", err
		}
		text, err := t.signed(in.Text, in.Sign)
		if err != nil {
			return "", err
		}
		return t.authorized(ctx, tool, actionKey, in.Peer, fmt.Sprintf("reply to message %d in %s: %s", in.ReplyToID, in.Peer, telegramClip(in.Text)), text, digest, 1, func(ctx context.Context, g ports.TelegramWriteGrant) ([]int, string, error) {
			sent, err := t.client.Send(ctx, ports.TelegramSend{Peer: in.Peer, Text: text, ReplyToID: in.ReplyToID, RandomID: g.RandomID})
			if err != nil {
				return nil, "", err
			}
			return []int{sent.MessageID}, sent.PeerRef, nil
		})
	case ports.TelegramToolSendMedia:
		var in telegramSendMediaArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if in.Path == "" {
			return "", fmt.Errorf("%w: path is required", ports.ErrTelegramInvalidInput)
		}
		if len(in.Caption) > telegramTextMax {
			return "", fmt.Errorf("%w: caption is too long", ports.ErrTelegramInvalidInput)
		}
		if err := telegramCheckControl("caption", in.Caption); err != nil {
			return "", err
		}
		if in.ReplyToID != 0 {
			if err := telegramCheckIDs([]int{in.ReplyToID}); err != nil {
				return "", err
			}
		}
		// A file is signed only when the owner asked for the signature (D-194); then the signature is the last line of its caption.
		caption, err := t.signed(in.Caption, in.Sign)
		if err != nil {
			return "", err
		}
		return t.authorized(ctx, tool, actionKey, in.Peer, "send file "+filepath.Base(in.Path)+" to "+in.Peer, caption, digest, 1, func(ctx context.Context, g ports.TelegramWriteGrant) ([]int, string, error) {
			sent, err := t.client.SendMedia(ctx, ports.TelegramSendMedia{Peer: in.Peer, Path: in.Path, Caption: caption, ReplyToID: in.ReplyToID, RandomID: g.RandomID})
			if err != nil {
				return nil, "", err
			}
			return []int{sent.MessageID}, sent.PeerRef, nil
		})
	case ports.TelegramToolForward:
		var in telegramForwardArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.FromPeer); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.ToPeer); err != nil {
			return "", err
		}
		if err := telegramCheckIDs(in.MessageIDs); err != nil {
			return "", err
		}
		if len(in.MessageIDs) > telegramForwardMax {
			return "", fmt.Errorf("%w: one forward carries at most %d messages; forward the rest in another call", ports.ErrTelegramInvalidInput, telegramForwardMax)
		}
		// A forward the owner asked to sign (D-194) is followed by a signed line, so the chat sees who forwarded the messages; without the signature
		// only the messages go. The line follows the accepted forward, so a forward Telegram refuses (a source gone, forwarding closed) leaves the chat
		// unchanged (IMPL-084 phase 7 R3-06).
		note := ""
		if in.Sign {
			signedNote, err := t.signed(fmt.Sprintf("пересылает сообщений: %d", len(in.MessageIDs)), true)
			if err != nil {
				return "", err
			}
			note = signedNote
		}
		count := len(in.MessageIDs)
		if note != "" {
			count++
		}
		summary := fmt.Sprintf("forward %d message(s) from %s to %s", len(in.MessageIDs), in.FromPeer, in.ToPeer)
		return t.authorized(ctx, tool, actionKey, in.ToPeer, summary, note, digest, count, func(ctx context.Context, g ports.TelegramWriteGrant) ([]int, string, error) {
			randomIDs := make([]int64, len(in.MessageIDs))
			for i := range randomIDs {
				randomIDs[i] = g.RandomID + int64(i) + 1
			}
			sent, fwdErr := t.client.Forward(ctx, ports.TelegramForward{FromPeer: in.FromPeer, MessageIDs: in.MessageIDs, ToPeer: in.ToPeer, RandomIDs: randomIDs})
			// Telegram accepted a forward whose answer lacks some ids: the messages went out, so the line still follows; the ids known are kept and
			// the outcome stays unknown for the ones it did not name (R4-03).
			if fwdErr != nil && !errors.Is(fwdErr, ports.ErrTelegramNoReceipt) {
				return nil, "", fwdErr
			}
			ids := make([]int, 0, len(sent)+1)
			peerRef := ""
			for _, s := range sent {
				if s.MessageID != 0 {
					ids = append(ids, s.MessageID)
				}
				if peerRef == "" {
					peerRef = s.PeerRef
				}
			}
			if note == "" {
				return ids, peerRef, fwdErr
			}
			last, err := t.client.Send(ctx, ports.TelegramSend{Peer: in.ToPeer, Text: note, RandomID: g.RandomID})
			if err != nil {
				// The messages went out, so the chat changed whatever the signed line did.
				return ids, peerRef, fmt.Errorf("%w: %s", errTelegramPartialSend, errors.Join(fwdErr, err).Error())
			}
			if peerRef == "" {
				peerRef = last.PeerRef
			}
			if last.MessageID != 0 {
				ids = append(ids, last.MessageID)
			}
			return ids, peerRef, fwdErr
		})
	case ports.TelegramToolReact:
		var in telegramReactArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if err := telegramCheckControl("emoji", in.Emoji); err != nil {
			return "", err
		}
		if err := telegramCheckIDs([]int{in.MessageID}); err != nil {
			return "", err
		}
		return t.authorized(ctx, tool, actionKey, in.Peer, fmt.Sprintf("react to message %d in %s", in.MessageID, in.Peer), in.Emoji, digest, 1, func(ctx context.Context, _ ports.TelegramWriteGrant) ([]int, string, error) {
			return []int{in.MessageID}, in.Peer, t.client.React(ctx, in.Peer, in.MessageID, in.Emoji)
		})
	case ports.TelegramToolMarkRead:
		var in telegramMarkReadArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if err := telegramCheckIDs([]int{in.MaxID}); err != nil {
			return "", err
		}
		return t.authorized(ctx, tool, actionKey, in.Peer, fmt.Sprintf("mark %s read up to message %d", in.Peer, in.MaxID), "", digest, 1, func(ctx context.Context, _ ports.TelegramWriteGrant) ([]int, string, error) {
			return []int{in.MaxID}, in.Peer, t.client.MarkRead(ctx, in.Peer, in.MaxID)
		})
	case ports.TelegramToolEdit:
		var in telegramEditArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if err := telegramCheckIDs([]int{in.MessageID}); err != nil {
			return "", err
		}
		if err := telegramCheckText(in.Text); err != nil {
			return "", err
		}
		// The edited text is signed when the owner asked for the signature (D-194), as the send was.
		text, err := t.signed(withoutLeadingSignature(in.Text), in.Sign)
		if err != nil {
			return "", err
		}
		return t.authorized(ctx, tool, actionKey, in.Peer, fmt.Sprintf("edit message %d in %s: %s", in.MessageID, in.Peer, telegramClip(in.Text)), text, digest, 1, func(ctx context.Context, _ ports.TelegramWriteGrant) ([]int, string, error) {
			return []int{in.MessageID}, in.Peer, t.client.Edit(ctx, in.Peer, in.MessageID, text)
		})
	case ports.TelegramToolDelete:
		var in telegramDeleteArgs
		if err := telegramDecode(args, &in); err != nil {
			return "", err
		}
		if err := telegramCheckPeer(in.Peer); err != nil {
			return "", err
		}
		if err := telegramCheckIDs(in.MessageIDs); err != nil {
			return "", err
		}
		summary := fmt.Sprintf("delete %d message(s) in %s", len(in.MessageIDs), in.Peer)
		return t.authorized(ctx, tool, actionKey, in.Peer, summary, "", digest, 1, func(ctx context.Context, _ ports.TelegramWriteGrant) ([]int, string, error) {
			return in.MessageIDs, in.Peer, t.client.Delete(ctx, in.Peer, in.MessageIDs, in.Revoke)
		})
	}
	return "", fmt.Errorf("unknown telegram write tool %q", tool)
}

// telegramRun performs the Telegram call of a write with its grant. It returns the message ids Telegram gave, the chat reference and the error.
type telegramRun func(ctx context.Context, grant ports.TelegramWriteGrant) (ids []int, peerRef string, err error)

// authorized is the one path of every write: the gate grants it, the send bucket admits it, run performs it once, and the outcome is reported
// to the gate. cost is how many messages the call counts for in the bucket. shown is the text the owner sees in the mark of the write; it is not part of the digest. A refusal before the grant sends nothing. A grant that already has a
// recorded outcome is not run again and takes nothing from the bucket: the outcome is replayed (see telegramReplay). The bucket is waited for
// before the grant is asked for, so no grant is held while the bucket refills and the authority a grant reflects is the one in force when the
// write runs, for the live loop and the Work alike (IMPL-084 phase 7 R3-03, R5-01). A wait that cannot end before the call's deadline is given up at
// once and the grant is still asked for, so a recorded outcome is replayed on any bucket with a live context (A09, R4-02); a fresh grant that
// could not wait, or that lost the bucket to another call, is reported as failed before anything was sent. A failure Telegram reports before it changes
// anything is reported as failed; a duplicate is confirmed without ids; any other error, after the call may have reached Telegram, is reported
// as unknown and never retried here.
func (t *TelegramTools) authorized(ctx context.Context, tool, actionKey, peer, summary, shown, digest string, cost int, run telegramRun) (string, error) {
	waitErr := t.limiter.ready(ctx, cost)
	// The name of the chat is read before the grant, so the mark of the write can show it. A write at the time limit asks Telegram for nothing.
	title := ""
	if !t.pastUntil() {
		title = t.ownerLabel(ctx, peer)
	}
	grant, err := t.gate.Authorize(ctx, ports.TelegramWriteCall{Tool: tool, ActionKey: actionKey, ArgsDigest: digest, Peer: peer, Summary: summary, Text: shown, PeerTitle: title})
	if err != nil {
		return "", err
	}
	// A recorded outcome is replayed whatever the bucket holds (A09, R4-02).
	if grant.Prior != nil {
		return telegramReplay(tool, peer, *grant.Prior)
	}
	var ids []int
	var peerRef string
	var runErr error
	if waitErr != nil {
		runErr = errTelegramRateLimited
	} else if _, ok := t.limiter.reserve(cost); !ok {
		runErr = errTelegramRateLimited
	}
	if runErr == nil && t.pastUntil() {
		runErr = errTelegramUntilPassed
	}
	if runErr == nil {
		checkCtx, cancel := t.untilContext(ctx)
		runErr = t.sameAccount(checkCtx)
		cancel()
	}
	// The limit wins over any refusal met while it passed, so the owner is never told of another account that is not there.
	if t.pastUntil() {
		runErr = errTelegramUntilPassed
	}
	if runErr == nil {
		runCtx, cancel := t.untilContext(ctx)
		ids, peerRef, runErr = run(runCtx, grant)
		cancel()
	}
	if peerRef == "" {
		peerRef = peer
	}
	// A write refused at the time limit asks Telegram for nothing more, not even the chat's name for the receipt. The name read before the grant
	// belongs to the chat the call named, so a receipt for that same reference reuses it; another canonical reference is looked up once.
	label := peerRef
	switch {
	case t.pastUntil():
	case peerRef == peer:
		label = title
	default:
		label = t.ownerLabel(ctx, peerRef)
	}
	receipt := ports.TelegramWriteReceipt{MessageIDs: ids, PeerRef: peerRef, Peer: label}
	var answer telegramWriteView
	switch {
	case runErr == nil:
		receipt.Status = ports.TelegramWriteConfirmed
		answer = telegramWriteView{Status: "sent", MessageIDs: ids, Peer: peerRef}
	case errors.Is(runErr, ports.ErrTelegramDuplicate):
		receipt.Status, receipt.MessageIDs = ports.TelegramWriteConfirmed, nil
		answer = telegramWriteView{Status: "already_sent", Peer: peerRef}
	case telegramRefusedBeforeSend(runErr):
		// Telegram changed nothing, so the receipt names no message.
		receipt.Status, receipt.Error, receipt.MessageIDs = ports.TelegramWriteFailed, runErr.Error(), nil
		receipt.Code = telegramFailureCode(runErr)
	default:
		receipt.Status, receipt.Error = ports.TelegramWriteUnknown, runErr.Error()
	}
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), telegramReportTimeout)
	defer cancel()
	if reportErr := t.gate.Report(reportCtx, grant, receipt); reportErr != nil {
		if receipt.Status == ports.TelegramWriteConfirmed {
			// The message went out; the model is told so it does not send it again under a new action.
			answer.Receipt = "not_recorded"
			return telegramJSON(answer), nil
		}
		return "", errors.Join(runErr, fmt.Errorf("the receipt of the %s call was not recorded: %w", tool, reportErr))
	}
	switch receipt.Status {
	case ports.TelegramWriteConfirmed:
		return telegramJSON(answer), nil
	case ports.TelegramWriteFailed:
		return "", runErr
	default:
		return "", fmt.Errorf("telegram did not confirm the %s call, so its outcome is unknown: it is never sent again, ask the owner: %w", tool, runErr)
	}
}

// ownerLabel names the chat of a write the way the owner reads it. A chat named by its @username is shown by it. A chat known by a canonical
// reference (user:, chat: or channel:) is resolved once, within telegramLabelTimeout and without a retry, and shown by its title, or by its
// @username when it has no title; a lookup that fails leaves the label empty and never fails the receipt. The name is never the text of the write.
func (t *TelegramTools) ownerLabel(ctx context.Context, peerRef string) string {
	if strings.HasPrefix(peerRef, "@") {
		return telegramLabelOf(peerRef)
	}
	if !strings.HasPrefix(peerRef, "user:") && !strings.HasPrefix(peerRef, "chat:") && !strings.HasPrefix(peerRef, "channel:") {
		return ""
	}
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), telegramLabelTimeout)
	defer cancel()
	lookup, cancelUntil := t.untilContext(lookup)
	defer cancelUntil()
	peer, err := t.client.Resolve(lookup, peerRef)
	if err != nil {
		return ""
	}
	if title := telegramLabelOf(peer.Title); title != "" {
		return title
	}
	if peer.Username != "" {
		return telegramLabelOf("@" + peer.Username)
	}
	return ""
}

// telegramLabelOf makes a name fit a receipt: control characters become spaces, the ends are trimmed, and the name is cut to telegramLabelMax runes.
func telegramLabelOf(name string) string {
	flat := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, name)
	runes := []rune(strings.TrimSpace(flat))
	if len(runes) > telegramLabelMax {
		runes = runes[:telegramLabelMax]
	}
	return strings.TrimSpace(string(runes))
}

// telegramFailureCode names a failed write with the safe code of its client error class, a short lower-case word for the owner's line. An
// error of no such class has no code.
func telegramFailureCode(err error) string {
	if refused, ok := errors.AsType[*ports.TelegramWriteRefused](err); ok {
		return refused.Code
	}
	switch {
	case errors.Is(err, errTelegramRateLimited):
		return ports.TelegramCodeRateLimited
	case errors.Is(err, ports.ErrTelegramFloodWait):
		return "flood_wait"
	case errors.Is(err, ports.ErrTelegramPeerNotFound):
		return "peer_not_found"
	case errors.Is(err, ports.ErrTelegramForbidden):
		return "forbidden"
	case errors.Is(err, ports.ErrTelegramMessageNotFound):
		return "message_not_found"
	case errors.Is(err, ports.ErrTelegramInvalidInput):
		return "invalid_input"
	case errors.Is(err, ports.ErrTelegramTooLarge):
		return "too_large"
	case errors.Is(err, ports.ErrTelegramNoMedia):
		return "no_media"
	case errors.Is(err, ports.ErrTelegramNotLoggedIn):
		return "not_logged_in"
	case errors.Is(err, ports.ErrTelegramNotConfigured):
		return "not_configured"
	}
	return ""
}

// telegramRefusedBeforeSend reports whether Telegram refused a call before it could change anything.
func telegramRefusedBeforeSend(err error) bool {
	if _, ok := errors.AsType[*ports.TelegramWriteRefused](err); ok {
		return true
	}
	for _, target := range []error{
		errTelegramRateLimited,
		ports.ErrTelegramNotConfigured, ports.ErrTelegramNotLoggedIn, ports.ErrTelegramPeerNotFound, ports.ErrTelegramMessageNotFound,
		ports.ErrTelegramForbidden, ports.ErrTelegramInvalidInput, ports.ErrTelegramTooLarge, ports.ErrTelegramNoMedia, ports.ErrTelegramFloodWait, ports.ErrTelegramNotSent,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// telegramDecode reads one strict JSON object into dst: unknown fields and trailing data are refused. Empty arguments are an empty object.
func telegramDecode(args json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %s", ports.ErrTelegramInvalidInput, err.Error())
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing data after the arguments", ports.ErrTelegramInvalidInput)
	}
	return nil
}

// telegramWriteIdentity derives the action key and the arguments digest of one write call. The digest is the hex SHA-256 of the canonical
// JSON of the decoded arguments, with keys sorted at every level, and the key is scope, tool and digest joined with colons. Two calls of
// one tool in one scope with equal arguments therefore share one key: the write gate grants them the same random id and Telegram dedupes the
// message. The key never depends on a per-call id, so a retry of an identical write cannot send it twice.
func telegramWriteIdentity(scope, tool string, args json.RawMessage) (key, digest string, err error) {
	if scope == "" {
		return "", "", fmt.Errorf("%w: a write needs the scope of its turn", ports.ErrTelegramInvalidInput)
	}
	canonical, err := telegramCanonical(args)
	if err != nil {
		return "", "", fmt.Errorf("%w: %s", ports.ErrTelegramInvalidInput, err.Error())
	}
	sum := sha256.Sum256([]byte(canonical))
	digest = hex.EncodeToString(sum[:])
	return scope + ":" + tool + ":" + digest, digest, nil
}

// telegramCanonical returns the canonical JSON of an arguments object: empty arguments are an empty object, keys are sorted at every level,
// and numbers are kept as written.
func telegramCanonical(args json.RawMessage) (string, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// telegramCheckPeer refuses an empty or oversized peer reference.
func telegramCheckPeer(peer string) error {
	if peer == "" || len(peer) > telegramPeerMax {
		return fmt.Errorf("%w: a chat reference is required and stays under %d bytes", ports.ErrTelegramInvalidInput, telegramPeerMax)
	}
	return nil
}

// telegramCheckText refuses an empty or oversized message text.
func telegramCheckText(text string) error {
	if text == "" || utf8.RuneCountInString(text) > telegramTextMax {
		return fmt.Errorf("%w: the text is required and holds at most %d characters", ports.ErrTelegramInvalidInput, telegramTextMax)
	}
	return telegramCheckControl("text", text)
}

// telegramCheckControl refuses a text that holds U+0000. Postgres keeps no such character, so the owner's mark of the write could not be stored
// and the grant with it. The refusal comes before any grant is asked for, and the model is told to remove the control characters and send again.
func telegramCheckControl(field, text string) error {
	if strings.ContainsRune(text, 0) {
		return fmt.Errorf("%w: the %s holds a NUL character (U+0000), which cannot be kept; remove the control characters from the %s and send it again", ports.ErrTelegramInvalidInput, field, field)
	}
	return nil
}

// telegramCheckIDs refuses an empty list or a non-positive message id.
func telegramCheckIDs(ids []int) error {
	if len(ids) == 0 || len(ids) > telegramBatchMax {
		return fmt.Errorf("%w: between 1 and %d message ids are required", ports.ErrTelegramInvalidInput, telegramBatchMax)
	}
	for _, id := range ids {
		if id <= 0 {
			return fmt.Errorf("%w: message ids are positive", ports.ErrTelegramInvalidInput)
		}
	}
	return nil
}

// telegramCheckLimit refuses a page size outside 0 (the default) to telegramMaxBatch.
func telegramCheckLimit(limit int) error {
	if limit < 0 || limit > telegramBatchMax {
		return fmt.Errorf("%w: the page size is between 1 and %d", ports.ErrTelegramInvalidInput, telegramBatchMax)
	}
	return nil
}

// telegramClip shortens text to a summary of at most 160 characters for the owner.
func telegramClip(text string) string {
	runes := []rune(text)
	if len(runes) <= 160 {
		return text
	}
	return string(runes[:160]) + "…"
}

// telegramMessageViews turns the messages of the port into the compact view the model reads.
func telegramMessageViews(list []ports.TelegramMessage) []telegramMessageView {
	out := make([]telegramMessageView, 0, len(list))
	for _, m := range list {
		text, cut := telegramTruncate(m.Text, telegramMessageTextMax)
		view := telegramMessageView{ID: m.ID, Peer: m.PeerRef, From: m.FromName, Text: text, TextTruncated: cut, ReplyTo: m.ReplyToID, Media: m.MediaKind, Out: m.Outgoing}
		if !m.Date.IsZero() {
			view.Date = m.Date.UTC().Format(time.RFC3339)
		}
		out = append(out, view)
	}
	return out
}

// telegramTruncate cuts text to at most max characters and reports whether it cut.
func telegramTruncate(text string, limit int) (string, bool) {
	if utf8.RuneCountInString(text) <= limit {
		return text, false
	}
	return string([]rune(text)[:limit]), true
}

// telegramPeerViewOf is the view of a peer; a peer the account does not hold has no view.
func telegramPeerViewOf(p ports.TelegramPeer, present bool) *telegramPeerView {
	if !present || p.Ref == "" {
		return nil
	}
	return &telegramPeerView{Ref: p.Ref, Kind: string(p.Kind), Title: p.Title, Username: p.Username, SavedMessages: p.Self}
}

// telegramJSON encodes a view as compact JSON. The views hold only strings, numbers and booleans, so encoding cannot fail.
func telegramJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// Views and arguments of the tools. The JSON names match the schemas of the port.

type telegramStatusView struct {
	Configured bool              `json:"configured"`
	LoggedIn   bool              `json:"logged_in"`
	Self       *telegramPeerView `json:"self,omitempty"`
}

type telegramPeerView struct {
	Ref      string `json:"ref"`
	Kind     string `json:"kind,omitempty"`
	Title    string `json:"title,omitempty"`
	Username string `json:"username,omitempty"`
	// SavedMessages marks the account's own chat (Saved Messages): the owner themself, never someone to correspond with.
	SavedMessages bool `json:"saved_messages,omitempty"`
}

type telegramLoginView struct {
	LoginID   string `json:"login_id,omitempty"`
	State     string `json:"state,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Error     string `json:"error,omitempty"`
	LoggedIn  bool   `json:"logged_in,omitempty"`
	Next      string `json:"next,omitempty"`
}

// telegramLoginNext tells the model how to show a new login to the owner: the QR code is drawn in the chat window, never quoted.
const telegramLoginNext = "Post a say sheet with a qr_login block whose login_id is this one, so the owner scans the code in the chat window. Never ask for a password in the text: the two-step password goes only into a secret question of that window."

type telegramDialogView struct {
	Peer           *telegramPeerView `json:"peer,omitempty"`
	TopMessageID   int               `json:"top_message_id"`
	TopMessageDate string            `json:"top_message_date,omitempty"`
	Unread         int               `json:"unread"`
	Archived       bool              `json:"archived,omitempty"`
}

type telegramDialogsView struct {
	Dialogs         []telegramDialogView `json:"dialogs"`
	NextOffsetToken string               `json:"next_offset_token,omitempty"`
}

type telegramMessageView struct {
	ID            int    `json:"id"`
	Peer          string `json:"peer,omitempty"`
	Date          string `json:"date,omitempty"`
	From          string `json:"from,omitempty"`
	Text          string `json:"text,omitempty"`
	TextTruncated bool   `json:"text_truncated,omitempty"`
	ReplyTo       int    `json:"reply_to,omitempty"`
	Media         string `json:"media,omitempty"`
	Out           bool   `json:"out,omitempty"`
}

type telegramMessagesView struct {
	Messages []telegramMessageView `json:"messages"`
}

type telegramPathView struct {
	Path string `json:"path"`
}

type telegramWriteView struct {
	Status     string `json:"status"`
	MessageIDs []int  `json:"message_ids,omitempty"`
	Peer       string `json:"peer,omitempty"`
	Receipt    string `json:"receipt,omitempty"`
}

type telegramPeerArgs struct {
	Peer string `json:"peer"`
}

type telegramLoginArgs struct {
	LoginID string `json:"login_id"`
}

type telegramDialogsArgs struct {
	Limit       int      `json:"limit"`
	Kinds       []string `json:"kinds"`
	OffsetToken string   `json:"offset_token"`
	Archived    bool     `json:"archived"`
}

// mergeDialogs puts the archived chats among the chats of the main list by the time of their newest message, newest first; a chat without
// a time keeps its place after the dated ones, and a chat of the main list is not repeated from the archive.
func mergeDialogs(main, archived []ports.TelegramDialog) []ports.TelegramDialog {
	out := make([]ports.TelegramDialog, 0, len(main)+len(archived))
	out = append(out, main...)
	seen := make(map[string]bool, len(main))
	for _, d := range main {
		seen[d.Peer.Ref] = true
	}
	for _, d := range archived {
		// Telegram answers the archive with the pinned chats of the main list too (Saved Messages): a chat is listed once.
		if !seen[d.Peer.Ref] {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TopMessageDate.After(out[j].TopMessageDate) })
	return out
}

type telegramHistoryArgs struct {
	Peer     string `json:"peer"`
	Limit    int    `json:"limit"`
	BeforeID int    `json:"before_id"`
	AfterID  int    `json:"after_id"`
}

type telegramSearchArgs struct {
	Peer  string `json:"peer"`
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

type telegramMarkReadArgs struct {
	Peer  string `json:"peer"`
	MaxID int    `json:"max_id"`
}

type telegramMediaArgs struct {
	Peer      string `json:"peer"`
	MessageID int    `json:"message_id"`
}

type telegramSendArgs struct {
	Peer      string `json:"peer"`
	Text      string `json:"text"`
	ReplyToID int    `json:"reply_to_id"`
	Silent    bool   `json:"silent"`
	Sign      bool   `json:"sign"`
}

type telegramSendMediaArgs struct {
	Peer      string `json:"peer"`
	Path      string `json:"path"`
	Caption   string `json:"caption"`
	ReplyToID int    `json:"reply_to_id"`
	Sign      bool   `json:"sign"`
}

type telegramReplyArgs struct {
	Peer      string `json:"peer"`
	ReplyToID int    `json:"reply_to_id"`
	Text      string `json:"text"`
	Sign      bool   `json:"sign"`
}

type telegramForwardArgs struct {
	FromPeer   string `json:"from_peer"`
	MessageIDs []int  `json:"message_ids"`
	ToPeer     string `json:"to_peer"`
	Sign       bool   `json:"sign"`
}

type telegramReactArgs struct {
	Peer      string `json:"peer"`
	MessageID int    `json:"message_id"`
	Emoji     string `json:"emoji"`
}

type telegramEditArgs struct {
	Peer      string `json:"peer"`
	MessageID int    `json:"message_id"`
	Text      string `json:"text"`
	Sign      bool   `json:"sign"`
}

type telegramDeleteArgs struct {
	Peer       string `json:"peer"`
	MessageIDs []int  `json:"message_ids"`
	Revoke     bool   `json:"revoke"`
}
