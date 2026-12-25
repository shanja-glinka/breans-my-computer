package telegramclient

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// msgHead is the part of a message the conversion reads.
type msgHead struct {
	id    int
	peer  tg.PeerClass
	from  tg.PeerClass
	date  int
	out   bool
	reply tg.MessageReplyHeaderClass
	text  string
	kind  string
}

// unpackMessages returns the messages, users and chats of a messages answer.
func unpackMessages(res tg.MessagesMessagesClass) ([]tg.MessageClass, []tg.UserClass, []tg.ChatClass) {
	switch r := res.(type) {
	case *tg.MessagesMessages:
		return r.Messages, r.Users, r.Chats
	case *tg.MessagesMessagesSlice:
		return r.Messages, r.Users, r.Chats
	case *tg.MessagesChannelMessages:
		return r.Messages, r.Users, r.Chats
	}
	return nil, nil, nil
}

// unpackDialogs returns the regular dialogs of a dialogs answer with its messages, users and chats.
func unpackDialogs(res tg.MessagesDialogsClass) ([]*tg.Dialog, []tg.MessageClass, []tg.UserClass, []tg.ChatClass) {
	var raw []tg.DialogClass
	var msgs []tg.MessageClass
	var users []tg.UserClass
	var chats []tg.ChatClass
	switch r := res.(type) {
	case *tg.MessagesDialogs:
		raw, msgs, users, chats = r.Dialogs, r.Messages, r.Users, r.Chats
	case *tg.MessagesDialogsSlice:
		raw, msgs, users, chats = r.Dialogs, r.Messages, r.Users, r.Chats
	}
	dialogs := make([]*tg.Dialog, 0, len(raw))
	for _, d := range raw {
		if dd, ok := d.(*tg.Dialog); ok {
			dialogs = append(dialogs, dd)
		}
	}
	return dialogs, msgs, users, chats
}

// unixTime converts a Telegram Unix time; zero stays the zero time.
func unixTime(sec int) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(sec), 0).UTC()
}

// msgKey names a message in a chat, for lookups across an answer.
func msgKey(ref string, id int) string {
	return ref + "#" + strconv.Itoa(id)
}

// messageDates indexes the send time of messages by chat and id.
func messageDates(msgs []tg.MessageClass) map[string]time.Time {
	out := make(map[string]time.Time, len(msgs))
	for _, m := range msgs {
		switch v := m.(type) {
		case *tg.Message:
			if ref, ok := peerRefOf(v.PeerID); ok {
				out[msgKey(ref, v.ID)] = unixTime(v.Date)
			}
		case *tg.MessageService:
			if ref, ok := peerRefOf(v.PeerID); ok {
				out[msgKey(ref, v.ID)] = unixTime(v.Date)
			}
		}
	}
	return out
}

// toMessage converts a message of an answer; users names the senders of that answer.
func (cn *conn) toMessage(m tg.MessageClass, users []tg.UserClass) (orchestration.TelegramMessage, bool) {
	switch v := m.(type) {
	case *tg.Message:
		msg := cn.messageOf(msgHead{
			id: v.ID, peer: v.PeerID, from: v.FromID, date: v.Date, out: v.Out,
			reply: v.ReplyTo, text: v.Message, kind: mediaKindOf(v.Media),
		}, users)
		msg.Links, msg.Version = hiddenLinks(v), messageVersion(v)
		return msg, true
	case *tg.MessageService:
		return cn.messageOf(msgHead{
			id: v.ID, peer: v.PeerID, from: v.FromID, date: v.Date, out: v.Out,
			reply: v.ReplyTo, kind: "service",
		}, users), true
	}
	return orchestration.TelegramMessage{}, false
}

// hiddenLinks are the addresses that lie under words of the message.
func hiddenLinks(m *tg.Message) []string {
	var out []string
	for _, e := range m.Entities {
		if link, ok := e.(*tg.MessageEntityTextURL); ok && !slices.Contains(out, link.URL) {
			out = append(out, link.URL)
		}
	}
	return out
}

// messageVersion tells one content of a message from another: its text, its hidden links and its file.
func messageVersion(m *tg.Message) string {
	media := mediaKindOf(m.Media)
	switch v := m.Media.(type) {
	case *tg.MessageMediaPhoto:
		if p, ok := v.Photo.(*tg.Photo); ok {
			media += ":" + strconv.FormatInt(p.ID, 10)
		}
	case *tg.MessageMediaDocument:
		if d, ok := v.Document.(*tg.Document); ok {
			media += ":" + strconv.FormatInt(d.ID, 10)
		}
	case *tg.MessageMediaWebPage, nil:
		media = "" // Telegram loads the preview of a link later
	default:
		media += ":" + strconv.Itoa(m.EditDate)
	}
	sum := sha256.Sum256([]byte(strings.Join(append([]string{media, m.Message}, hiddenLinks(m)...), "\x00")))
	return hex.EncodeToString(sum[:])
}

// messageOf builds the port message from its head and resolves the sender's name.
func (cn *conn) messageOf(h msgHead, users []tg.UserClass) orchestration.TelegramMessage {
	peerRef, _ := peerRefOf(h.peer)
	fromRef, _ := peerRefOf(h.from)
	if fromRef == "" && !h.out && strings.HasPrefix(peerRef, "user:") {
		// Telegram names no sender of an incoming message of a personal chat: the other person of the chat wrote it. Without the name
		// the model cannot tell who asks "what is my name".
		fromRef = peerRef
	}
	msg := orchestration.TelegramMessage{
		ID:        h.id,
		PeerRef:   peerRef,
		FromRef:   fromRef,
		FromName:  cn.senderName(fromRef, users),
		Date:      unixTime(h.date),
		Text:      h.text,
		MediaKind: h.kind,
		Outgoing:  h.out,
	}
	if r, ok := h.reply.(*tg.MessageReplyHeader); ok {
		msg.ReplyToID = r.ReplyToMsgID
	}
	return msg
}

// senderName returns the display name of a sender from the answer, or from the cache.
func (cn *conn) senderName(ref string, users []tg.UserClass) string {
	if ref == "" {
		return ""
	}
	for _, u := range users {
		if user, ok := u.(*tg.User); ok && ref == fmt.Sprintf("user:%d", user.ID) {
			return displayName(user)
		}
	}
	if peer, ok := cn.peers.peer(ref); ok {
		return peer.Title
	}
	return ""
}

// mediaKindOf names the kind of the media a message carries; it is empty for text.
func mediaKindOf(media tg.MessageMediaClass) string {
	switch m := media.(type) {
	case nil:
		return ""
	case *tg.MessageMediaPhoto:
		return "photo"
	case *tg.MessageMediaDocument:
		switch {
		case m.Voice:
			return "voice"
		case m.Round:
			return "video_note"
		}
		if d, ok := m.Document.(*tg.Document); ok {
			for _, a := range d.Attributes {
				switch a.(type) {
				case *tg.DocumentAttributeSticker:
					return "sticker"
				case *tg.DocumentAttributeAnimated:
					return "animation"
				case *tg.DocumentAttributeVideo:
					return "video"
				case *tg.DocumentAttributeAudio:
					return "audio"
				}
			}
		}
		return "document"
	case *tg.MessageMediaGeo, *tg.MessageMediaGeoLive:
		return "geo"
	case *tg.MessageMediaContact:
		return "contact"
	case *tg.MessageMediaPoll:
		return "poll"
	case *tg.MessageMediaWebPage:
		return "webpage"
	case *tg.MessageMediaEmpty:
		return ""
	}
	return "other"
}

// sortNewestFirst orders messages by id, newest first.
func sortNewestFirst(msgs []orchestration.TelegramMessage) {
	slices.SortFunc(msgs, func(a, b orchestration.TelegramMessage) int {
		return cmp.Compare(b.ID, a.ID)
	})
}

// clampLimit returns n, or def when n is not set, capped at max.
func clampLimit(n, def, limit int) int {
	if n <= 0 {
		return def
	}
	return min(n, limit)
}
