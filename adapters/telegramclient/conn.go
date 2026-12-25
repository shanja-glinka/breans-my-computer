package telegramclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// defaultLimit is the page size when the caller sets none.
	defaultLimit = 20
	// maxLimit is the largest page Telegram serves in one call.
	maxLimit = 100
	// maxBatch is the largest number of messages in one call that touches several messages.
	maxBatch = 100
	// maxScanPages bounds the dialog scan that looks up a peer the cache does not know.
	maxScanPages = 10
)

// conn runs the calls of the port on one connection. It is built by the client's run goroutine; tests build it over a fake invoker.
type conn struct {
	api         *tg.Client
	auth        *auth.Client
	qr          qrlogin.QR
	logOut      func(context.Context) error
	peers       *peerCache
	now         func() time.Time
	log         *slog.Logger
	maxUpload   int64
	maxDownload int64
}

// status reports whether the session is authorized and who it belongs to.
func (cn *conn) status(ctx context.Context) (orchestration.TelegramStatus, error) {
	st := orchestration.TelegramStatus{Configured: true}
	res, err := cn.auth.Status(ctx)
	if err != nil {
		mapped := mapRPCError(err)
		if errors.Is(mapped, orchestration.ErrTelegramNotLoggedIn) {
			return st, nil
		}
		return st, mapped
	}
	if res == nil || !res.Authorized || res.User == nil {
		return st, nil
	}
	cn.peers.putUser(res.User)
	st.LoggedIn = true
	st.Self = peerOfUser(res.User)
	return st, nil
}

// resolve turns a reference into the input form Telegram needs and the canonical peer. A reference the
// cache does not know is looked up through the username or through the dialogs.
func (cn *conn) resolve(ctx context.Context, ref string) (tg.InputPeerClass, orchestration.TelegramPeer, error) {
	pr, err := parsePeerRef(ref)
	if err != nil {
		return nil, orchestration.TelegramPeer{}, err
	}
	if pr.kind == refUsername {
		canon, err := cn.canonicalForUsername(ctx, pr.username)
		if err != nil {
			return nil, orchestration.TelegramPeer{}, err
		}
		if pr, err = parsePeerRef(canon); err != nil {
			return nil, orchestration.TelegramPeer{}, err
		}
	}
	switch pr.kind {
	case refMe:
		st, err := cn.status(ctx)
		if err != nil {
			return nil, orchestration.TelegramPeer{}, err
		}
		if !st.LoggedIn {
			return nil, orchestration.TelegramPeer{}, orchestration.ErrTelegramNotLoggedIn
		}
		return &tg.InputPeerSelf{}, st.Self, nil
	case refChat:
		canon := pr.canonical()
		peer, ok := cn.peers.peer(canon)
		if !ok {
			peer = orchestration.TelegramPeer{Ref: canon, Kind: orchestration.TelegramPeerGroup, ID: pr.id}
		}
		return &tg.InputPeerChat{ChatID: pr.id}, peer, nil
	case refUser, refChannel:
		canon := pr.canonical()
		if in, peer, ok := cn.peers.lookup(canon); ok {
			return in, peer, nil
		}
		found, err := cn.scanDialogs(ctx, canon)
		if err != nil {
			return nil, orchestration.TelegramPeer{}, err
		}
		if found {
			if in, peer, ok := cn.peers.lookup(canon); ok {
				return in, peer, nil
			}
		}
		return nil, orchestration.TelegramPeer{}, orchestration.ErrTelegramPeerNotFound
	}
	return nil, orchestration.TelegramPeer{}, errInvalid("peer reference")
}

// canonicalForUsername returns the canonical reference of a public username, asking Telegram when the cache does not know it.
func (cn *conn) canonicalForUsername(ctx context.Context, name string) (string, error) {
	if ref, ok := cn.peers.refByUsername(name); ok {
		return ref, nil
	}
	res, err := cn.api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: name})
	if err != nil {
		return "", mapRPCError(err)
	}
	cn.peers.absorb(res.Users, res.Chats)
	ref, ok := peerRefOf(res.Peer)
	if !ok {
		return "", orchestration.ErrTelegramPeerNotFound
	}
	return ref, nil
}

// scanDialogs walks the dialog list, then the archive, until it finds the canonical peer, which fills the cache.
func (cn *conn) scanDialogs(ctx context.Context, canon string) (bool, error) {
	for _, archived := range []bool{false, true} {
		found, err := cn.scanFolder(ctx, canon, archived)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// scanFolder walks one folder of the dialog list, the main one or the archive, until it finds the canonical peer.
func (cn *conn) scanFolder(ctx context.Context, canon string, archived bool) (bool, error) {
	token := ""
	for range maxScanPages {
		page, err := cn.dialogs(ctx, orchestration.TelegramDialogQuery{Limit: maxLimit, OffsetToken: token, Archived: archived})
		if err != nil {
			return false, err
		}
		for _, d := range page.Dialogs {
			if d.Peer.Ref == canon {
				return true, nil
			}
		}
		if page.NextOffsetToken == "" {
			return false, nil
		}
		token = page.NextOffsetToken
	}
	return false, nil
}

// dialogs returns one page of the dialog list, newest first, and the token of the next page.
func (cn *conn) dialogs(ctx context.Context, q orchestration.TelegramDialogQuery) (orchestration.TelegramDialogPage, error) {
	limit := clampLimit(q.Limit, defaultLimit, maxLimit)
	req := &tg.MessagesGetDialogsRequest{Limit: limit, OffsetPeer: &tg.InputPeerEmpty{}}
	if q.Archived {
		req.SetFolderID(1)
	}
	if q.OffsetToken != "" {
		off, err := decodeOffset(q.OffsetToken)
		if err != nil {
			return orchestration.TelegramDialogPage{}, err
		}
		in, _, ok := cn.peers.lookup(off.ref)
		if !ok {
			return orchestration.TelegramDialogPage{}, errInvalid("stale dialog offset token")
		}
		req.OffsetDate, req.OffsetID, req.OffsetPeer = off.date, off.msgID, in
	}
	res, err := cn.api.MessagesGetDialogs(ctx, req)
	if err != nil {
		return orchestration.TelegramDialogPage{}, mapRPCError(err)
	}
	dialogs, msgs, users, chats := unpackDialogs(res)
	cn.peers.absorb(users, chats)
	dates := messageDates(msgs)
	page := orchestration.TelegramDialogPage{}
	var lastRef string
	var lastID, lastDate int
	for _, d := range dialogs {
		ref, ok := peerRefOf(d.Peer)
		if !ok {
			continue
		}
		date := dates[msgKey(ref, d.TopMessage)]
		lastRef, lastID = ref, d.TopMessage
		lastDate = 0
		if !date.IsZero() {
			lastDate = int(date.Unix())
		}
		peer, known := cn.peers.peer(ref)
		if !known {
			pr, _ := parsePeerRef(ref)
			peer = orchestration.TelegramPeer{Ref: ref, Kind: kindOfRef(ref), ID: pr.id}
		}
		if !kindAllowed(q.Kinds, peer.Kind) {
			continue
		}
		page.Dialogs = append(page.Dialogs, orchestration.TelegramDialog{
			Peer: peer, TopMessageID: d.TopMessage, TopMessageDate: date, UnreadCount: d.UnreadCount, Archived: q.Archived,
		})
	}
	if len(dialogs) >= limit && lastRef != "" && lastDate > 0 {
		page.NextOffsetToken = encodeOffset(lastDate, lastID, lastRef)
	}
	return page, nil
}

// kindAllowed reports whether a peer kind passes the filter; an empty filter passes every kind. It is the filter of the dialog scan that looks a
// peer up; the dialogs a caller asks for on behalf of the model name their kinds, and [Client.Dialogs] makes an empty list mean personal chats.
func kindAllowed(kinds []orchestration.TelegramPeerKind, k orchestration.TelegramPeerKind) bool {
	return len(kinds) == 0 || slices.Contains(kinds, k)
}

// history returns messages of one chat, newest first.
func (cn *conn) history(ctx context.Context, peerRef string, q orchestration.TelegramHistoryQuery) ([]orchestration.TelegramMessage, error) {
	if q.BeforeID > 0 && q.AfterID > 0 {
		return nil, errInvalid("history bounds")
	}
	in, _, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return nil, err
	}
	limit := clampLimit(q.Limit, defaultLimit, maxLimit)
	req := &tg.MessagesGetHistoryRequest{Peer: in, Limit: limit}
	switch {
	case q.BeforeID > 0:
		req.OffsetID = q.BeforeID
	case q.AfterID > 0:
		// A negative add_offset counts from the given id towards newer messages.
		req.OffsetID = q.AfterID
		req.AddOffset = -limit
	}
	res, err := cn.api.MessagesGetHistory(ctx, req)
	if err != nil {
		return nil, mapRPCError(err)
	}
	return cn.messagesOf(res), nil
}

// messagesOf converts a messages answer, caches its peers and sorts the result newest first.
func (cn *conn) messagesOf(res tg.MessagesMessagesClass) []orchestration.TelegramMessage {
	msgs, users, chats := unpackMessages(res)
	cn.peers.absorb(users, chats)
	out := make([]orchestration.TelegramMessage, 0, len(msgs))
	for _, m := range msgs {
		if msg, ok := cn.toMessage(m, users); ok {
			out = append(out, msg)
		}
	}
	sortNewestFirst(out)
	return out
}

// search finds messages containing query in one chat, or in the personal chats when peerRef is empty: a group or a channel is searched only
// when the call names it as peerRef.
func (cn *conn) search(ctx context.Context, peerRef, query string, limit int) ([]orchestration.TelegramMessage, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errInvalid("search query")
	}
	n := clampLimit(limit, defaultLimit, maxLimit)
	var res tg.MessagesMessagesClass
	var err error
	if strings.TrimSpace(peerRef) == "" {
		res, err = cn.api.MessagesSearchGlobal(ctx, &tg.MessagesSearchGlobalRequest{
			Q: q, Filter: &tg.InputMessagesFilterEmpty{}, OffsetPeer: &tg.InputPeerEmpty{}, Limit: n, UsersOnly: true,
		})
	} else {
		in, _, rerr := cn.resolve(ctx, peerRef)
		if rerr != nil {
			return nil, rerr
		}
		res, err = cn.api.MessagesSearch(ctx, &tg.MessagesSearchRequest{
			Peer: in, Q: q, Filter: &tg.InputMessagesFilterEmpty{}, Limit: n,
		})
	}
	if err != nil {
		return nil, mapRPCError(err)
	}
	return cn.messagesOf(res), nil
}

// send sends a text message. The caller's random id makes a retry harmless: Telegram answers a repeat with RANDOM_ID_DUPLICATE.
func (cn *conn) send(ctx context.Context, s orchestration.TelegramSend) (orchestration.TelegramSent, error) {
	if strings.TrimSpace(s.Text) == "" {
		return orchestration.TelegramSent{}, errInvalid("message text")
	}
	if s.RandomID == 0 {
		return orchestration.TelegramSent{}, errInvalid("random id")
	}
	in, peer, err := cn.resolve(ctx, s.Peer)
	if err != nil {
		return orchestration.TelegramSent{}, notSent(err)
	}
	upd, err := cn.api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer: in, Message: s.Text, RandomID: s.RandomID, Silent: s.SilentNo, ReplyTo: replyTo(s.ReplyToID),
	})
	if err != nil {
		return orchestration.TelegramSent{}, mapRPCError(err)
	}
	return cn.receipt(upd, s.RandomID, peer.Ref)
}

// receipt reads the receipt of one sent message from the answer of its send.
func (cn *conn) receipt(upd tg.UpdatesClass, randomID int64, peerRef string) (orchestration.TelegramSent, error) {
	rc := parseSent(upd, cn.now())
	id, ok := rc.messageID(randomID)
	if !ok {
		id, ok = rc.shortMessageID()
	}
	if !ok {
		return orchestration.TelegramSent{}, orchestration.ErrTelegramNoReceipt
	}
	return orchestration.TelegramSent{MessageID: id, Date: rc.date, PeerRef: peerRef}, nil
}

// sendMedia uploads a local file and sends it with an optional caption.
func (cn *conn) sendMedia(ctx context.Context, m orchestration.TelegramSendMedia) (orchestration.TelegramSent, error) {
	if m.RandomID == 0 {
		return orchestration.TelegramSent{}, errInvalid("random id")
	}
	if strings.TrimSpace(m.Path) == "" {
		return orchestration.TelegramSent{}, errInvalid("media path")
	}
	info, err := os.Lstat(m.Path)
	if err != nil {
		return orchestration.TelegramSent{}, fmt.Errorf("%w: media path: %w", orchestration.ErrTelegramInvalidInput, err)
	}
	if !info.Mode().IsRegular() {
		return orchestration.TelegramSent{}, errInvalid("media must be a regular file")
	}
	if info.Size() > cn.maxUpload {
		return orchestration.TelegramSent{}, fmt.Errorf("%w: %d bytes", orchestration.ErrTelegramTooLarge, info.Size())
	}
	in, peer, err := cn.resolve(ctx, m.Peer)
	if err != nil {
		return orchestration.TelegramSent{}, notSent(err)
	}
	media, err := cn.uploadFile(ctx, m.Path)
	if err != nil {
		return orchestration.TelegramSent{}, notSent(err)
	}
	upd, err := cn.api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
		Peer: in, Media: media, Message: m.Caption, RandomID: m.RandomID, ReplyTo: replyTo(m.ReplyToID),
	})
	if err != nil {
		return orchestration.TelegramSent{}, mapRPCError(err)
	}
	return cn.receipt(upd, m.RandomID, peer.Ref)
}

// forward copies messages to another chat; one receipt per message, in the order of the request.
func (cn *conn) forward(ctx context.Context, f orchestration.TelegramForward) ([]orchestration.TelegramSent, error) {
	if len(f.MessageIDs) == 0 || len(f.MessageIDs) != len(f.RandomIDs) || len(f.MessageIDs) > maxBatch {
		return nil, errInvalid("forward batch")
	}
	if slices.Contains(f.RandomIDs, 0) {
		return nil, errInvalid("random id")
	}
	fromIn, _, err := cn.resolve(ctx, f.FromPeer)
	if err != nil {
		return nil, notSent(err)
	}
	toIn, toPeer, err := cn.resolve(ctx, f.ToPeer)
	if err != nil {
		return nil, notSent(err)
	}
	upd, err := cn.api.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
		FromPeer: fromIn, ID: f.MessageIDs, RandomID: f.RandomIDs, ToPeer: toIn,
	})
	if err != nil {
		return nil, mapRPCError(err)
	}
	rc := parseSent(upd, cn.now())
	out := make([]orchestration.TelegramSent, len(f.RandomIDs))
	missing := false
	for i, rid := range f.RandomIDs {
		id, ok := rc.messageID(rid)
		if !ok {
			missing = true
		}
		out[i] = orchestration.TelegramSent{MessageID: id, Date: rc.date, PeerRef: toPeer.Ref}
	}
	if missing {
		return out, orchestration.ErrTelegramNoReceipt
	}
	return out, nil
}

// react sets an emoji reaction; an empty emoji removes the account's reaction.
func (cn *conn) react(ctx context.Context, peerRef string, msgID int, emoji string) error {
	if msgID <= 0 {
		return errInvalid("message id")
	}
	in, _, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return notSent(err)
	}
	var reactions []tg.ReactionClass
	if emoji != "" {
		reactions = []tg.ReactionClass{&tg.ReactionEmoji{Emoticon: emoji}}
	}
	_, err = cn.api.MessagesSendReaction(ctx, &tg.MessagesSendReactionRequest{Peer: in, MsgID: msgID, Reaction: reactions})
	return mapRPCError(err)
}

// markRead marks a chat read up to maxID.
func (cn *conn) markRead(ctx context.Context, peerRef string, maxID int) error {
	if maxID <= 0 {
		return errInvalid("message id")
	}
	in, _, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return notSent(err)
	}
	if ch, ok := inputChannelOf(in); ok {
		marked, err := cn.api.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{Channel: ch, MaxID: maxID})
		if err != nil {
			return mapRPCError(err)
		}
		if !marked {
			// Telegram answered without marking the channel read: the write is not confirmed, and nothing changed (IMPL-084 phase 7 R2-07).
			return fmt.Errorf("%w: telegram did not mark the channel read", orchestration.ErrTelegramForbidden)
		}
		return nil
	}
	_, err = cn.api.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: in, MaxID: maxID})
	return mapRPCError(err)
}

// notSent marks a failure met before the call that changes the chat was made, such as resolving the chat or reading the messages to change:
// nothing was sent, so the write is refused rather than unknown.
func notSent(err error) error { return fmt.Errorf("%w: %w", orchestration.ErrTelegramNotSent, err) }

// edit replaces the text of a message the account sent.
func (cn *conn) edit(ctx context.Context, peerRef string, msgID int, text string) error {
	if msgID <= 0 {
		return errInvalid("message id")
	}
	if strings.TrimSpace(text) == "" {
		return errInvalid("message text")
	}
	in, peer, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return notSent(err)
	}
	if err := cn.ownMessages(ctx, in, peer, []int{msgID}); err != nil {
		return notSent(err)
	}
	_, err = cn.api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{Peer: in, ID: msgID, Message: text})
	return mapRPCError(err)
}

// messagesByID reads the messages with these ids; Telegram names no chat for the ids of users and groups, so the caller checks it.
func (cn *conn) messagesByID(ctx context.Context, in tg.InputPeerClass, ids []int) (tg.MessagesMessagesClass, error) {
	req := make([]tg.InputMessageClass, len(ids))
	for i, id := range ids {
		req[i] = &tg.InputMessageID{ID: id}
	}
	var res tg.MessagesMessagesClass
	var err error
	if ch, ok := inputChannelOf(in); ok {
		res, err = cn.api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{Channel: ch, ID: req})
	} else {
		res, err = cn.api.MessagesGetMessages(ctx, req)
	}
	return res, mapRPCError(err)
}

// messages returns the named messages of the chat in the order of ids. One that is gone or lies in another chat is not found.
func (cn *conn) messages(ctx context.Context, peerRef string, ids []int) ([]orchestration.TelegramMessage, error) {
	if len(ids) == 0 || len(ids) > maxBatch {
		return nil, errInvalid("message ids")
	}
	in, peer, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return nil, err
	}
	res, err := cn.messagesByID(ctx, in, ids)
	if err != nil {
		return nil, err
	}
	found := make(map[int]orchestration.TelegramMessage, len(ids))
	for _, m := range cn.messagesOf(res) {
		if m.PeerRef == peer.Ref {
			found[m.ID] = m
		}
	}
	out := make([]orchestration.TelegramMessage, 0, len(ids))
	for _, id := range ids {
		m, ok := found[id]
		if !ok {
			return nil, orchestration.ErrTelegramMessageNotFound
		}
		out = append(out, m)
	}
	return out, nil
}

// ownMessages proves that every id names a message of this chat that the account itself sent, by reading the messages before the call that
// changes them. Telegram edits and deletes by id alone in a chat of users and groups, and a moderator may delete another's post in a channel,
// so the id alone proves nothing. A message that is missing or empty is not found; one that lies in another chat, or was sent by someone else
// (or is a service message), is forbidden. Nothing is changed when any id fails.
func (cn *conn) ownMessages(ctx context.Context, in tg.InputPeerClass, peer orchestration.TelegramPeer, ids []int) error {
	res, err := cn.messagesByID(ctx, in, ids)
	if err != nil {
		return err
	}
	msgs, _, _ := unpackMessages(res)
	sent := make(map[int]*tg.Message, len(msgs))
	for _, m := range msgs {
		if v, ok := m.(*tg.Message); ok {
			sent[v.ID] = v
		}
	}
	for _, id := range ids {
		m, ok := sent[id]
		if !ok {
			return orchestration.ErrTelegramMessageNotFound
		}
		if ref, _ := peerRefOf(m.PeerID); ref != peer.Ref || !m.Out {
			return fmt.Errorf("%w: message %d is not a message this account sent in this chat", orchestration.ErrTelegramForbidden, id)
		}
	}
	return nil
}

// remove deletes messages the account sent in the chat; in a channel Telegram removes them for everyone, elsewhere revoke decides. The delete
// call of a chat of users and groups names no peer, so the ownership of every id is proven first (see ownMessages).
func (cn *conn) remove(ctx context.Context, peerRef string, ids []int, revoke bool) error {
	if len(ids) == 0 || len(ids) > maxBatch {
		return errInvalid("message ids")
	}
	in, peer, err := cn.resolve(ctx, peerRef)
	if err != nil {
		return notSent(err)
	}
	if err := cn.ownMessages(ctx, in, peer, ids); err != nil {
		return notSent(err)
	}
	if ch, ok := inputChannelOf(in); ok {
		_, err = cn.api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{Channel: ch, ID: ids})
		return mapRPCError(err)
	}
	_, err = cn.api.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{Revoke: revoke, ID: ids})
	return mapRPCError(err)
}

// passwordHint returns the hint of the two-step password, or "" when it cannot be read.
func (cn *conn) passwordHint(ctx context.Context) string {
	pw, err := cn.api.AccountGetPassword(ctx)
	if err != nil || pw == nil {
		return ""
	}
	return pw.Hint
}

// logout ends the session; a session that is already logged out counts as done.
func (cn *conn) logout(ctx context.Context) error {
	if cn.logOut == nil {
		return nil
	}
	err := cn.logOut(ctx)
	if err == nil {
		return nil
	}
	mapped := mapRPCError(err)
	if errors.Is(mapped, orchestration.ErrTelegramNotLoggedIn) {
		return nil
	}
	return mapped
}

// replyTo builds the reply header of a send, or nil when the message is not a reply.
func replyTo(id int) tg.InputReplyToClass {
	if id <= 0 {
		return nil
	}
	return &tg.InputReplyToMessage{ReplyToMsgID: id}
}

// inputChannelOf returns the channel form of a channel peer.
func inputChannelOf(in tg.InputPeerClass) (*tg.InputChannel, bool) {
	p, ok := in.(*tg.InputPeerChannel)
	if !ok {
		return nil, false
	}
	return &tg.InputChannel{ChannelID: p.ChannelID, AccessHash: p.AccessHash}, true
}
