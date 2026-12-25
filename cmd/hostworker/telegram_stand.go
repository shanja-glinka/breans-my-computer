//go:build stand

package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// standTelegramVariable names the file with the chats of the stand's Telegram account; the development stand alone sets it.
const standTelegramVariable = "BREANS_STAND_TELEGRAM"

// standTelegram answers for Telegram on the local stand: an account in memory with the chats of a file, so that the path from another person's
// words to the owner's press runs without anybody's real account. What goes out is added to the file with the suffix ".sent", one JSON object a
// line. Only a build with the tag "stand" holds this file.
func standTelegram() hostTelegram {
	path := os.Getenv(standTelegramVariable)
	if path == "" {
		return nil
	}
	t := &memoryTelegram{sent: path + ".sent", used: map[int64]bool{}}
	raw, err := os.ReadFile(path) //nolint:gosec // the stand names its own file
	if err != nil || json.Unmarshal(raw, &t.chats) != nil {
		return nil
	}
	for _, chat := range t.chats {
		for i := range chat.Messages {
			t.number(&chat.Messages[i], time.Now().Add(-time.Duration(len(chat.Messages)-i)*time.Minute))
		}
	}
	return t
}

type memoryChat struct {
	Ref      string          `json:"ref"`
	Title    string          `json:"title"`
	Username string          `json:"username"`
	Messages []memoryMessage `json:"messages"`
}

type memoryMessage struct {
	Out  bool   `json:"out"`
	Text string `json:"text"`

	id, edits int
	at        time.Time
}

type memoryTelegram struct {
	sent string

	mu    sync.Mutex
	chats []*memoryChat
	last  int
	used  map[int64]bool
}

func (t *memoryTelegram) number(m *memoryMessage, at time.Time) {
	t.last++
	m.id, m.at = t.last, at
}

// record tells the person who tests what left the account. The caller holds t.mu.
func (t *memoryTelegram) record(action, peer, text string) error {
	line, err := json.Marshal(map[string]string{"at": time.Now().Format(time.RFC3339), "action": action, "peer": peer, "text": text})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(t.sent, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // the write is checked
	_, err = f.Write(append(line, '\n'))
	return err
}

func (c *memoryChat) peer() ports.TelegramPeer {
	kind := ports.TelegramPeerUser
	if strings.HasPrefix(c.Ref, "chat:") {
		kind = ports.TelegramPeerGroup
	} else if strings.HasPrefix(c.Ref, "channel:") {
		kind = ports.TelegramPeerChannel
	}
	_, number, _ := strings.Cut(c.Ref, ":")
	id, _ := strconv.ParseInt(number, 10, 64)
	return ports.TelegramPeer{Ref: c.Ref, Kind: kind, ID: id, Title: c.Title, Username: c.Username}
}

func (c *memoryChat) message(m memoryMessage) ports.TelegramMessage {
	out := ports.TelegramMessage{ID: m.id, PeerRef: c.Ref, FromRef: c.Ref, FromName: c.Title, Date: m.at, Text: m.Text, Outgoing: m.Out, Version: strconv.Itoa(m.edits)}
	if m.Out {
		out.FromRef, out.FromName = memorySelf().Ref, memorySelf().Title
	}
	return out
}

func memorySelf() ports.TelegramPeer {
	return ports.TelegramPeer{Ref: "user:1000", Kind: ports.TelegramPeerUser, ID: 1000, Title: "Stand", Self: true}
}

// find returns the chat of a reference. The caller holds t.mu.
func (t *memoryTelegram) find(ref string) (*memoryChat, error) {
	for _, c := range t.chats {
		if c.Ref == ref || c.Username != "" && strings.EqualFold("@"+c.Username, ref) {
			return c, nil
		}
	}
	return nil, ports.ErrTelegramPeerNotFound
}

func (t *memoryTelegram) Status(context.Context) (ports.TelegramStatus, error) {
	return ports.TelegramStatus{Configured: true, LoggedIn: true, Self: memorySelf()}, nil
}

func (t *memoryTelegram) StartQRLogin(context.Context) (string, error) {
	return "", ports.ErrTelegramAlreadyLoggedIn
}

func (t *memoryTelegram) LoginState(string) (ports.TelegramLoginState, error) {
	return ports.TelegramLoginState{}, ports.ErrTelegramLoginUnknown
}

func (t *memoryTelegram) SubmitPassword(context.Context, string, string) error {
	return ports.ErrTelegramLoginNotWaiting
}

func (t *memoryTelegram) CancelLogin(string) {}

func (t *memoryTelegram) Logout(context.Context) error { return ports.ErrTelegramForbidden }

func (t *memoryTelegram) Prune(time.Duration) (int, error) { return 0, nil }

func (t *memoryTelegram) Close() error { return nil }

func (t *memoryTelegram) Dialogs(_ context.Context, q ports.TelegramDialogQuery) (ports.TelegramDialogPage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var page ports.TelegramDialogPage
	for _, c := range t.chats {
		peer := c.peer()
		if q.Archived || len(q.Kinds) == 0 && peer.Kind != ports.TelegramPeerUser || len(q.Kinds) > 0 && !slices.Contains(q.Kinds, peer.Kind) {
			continue
		}
		d := ports.TelegramDialog{Peer: peer}
		if n := len(c.Messages); n > 0 {
			d.TopMessageID, d.TopMessageDate = c.Messages[n-1].id, c.Messages[n-1].at
		}
		page.Dialogs = append(page.Dialogs, d)
	}
	return page, nil
}

func (t *memoryTelegram) Resolve(_ context.Context, ref string) (ports.TelegramPeer, error) {
	if ref == "me" || ref == memorySelf().Ref {
		return memorySelf(), nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	c, err := t.find(ref)
	if err != nil {
		return ports.TelegramPeer{}, err
	}
	return c.peer(), nil
}

func (t *memoryTelegram) History(_ context.Context, ref string, q ports.TelegramHistoryQuery) ([]ports.TelegramMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, err := t.find(ref)
	if err != nil {
		return nil, err
	}
	var out []ports.TelegramMessage
	for _, m := range slices.Backward(c.Messages) {
		if (q.BeforeID == 0 || m.id < q.BeforeID) && (q.AfterID == 0 || m.id > q.AfterID) && (len(out) < q.Limit || q.Limit == 0) {
			out = append(out, c.message(m))
		}
	}
	return out, nil
}

func (t *memoryTelegram) Messages(_ context.Context, ref string, ids []int) ([]ports.TelegramMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, err := t.find(ref)
	if err != nil {
		return nil, err
	}
	var out []ports.TelegramMessage
	for _, id := range ids {
		i := slices.IndexFunc(c.Messages, func(m memoryMessage) bool { return m.id == id })
		if i < 0 {
			return nil, ports.ErrTelegramMessageNotFound
		}
		out = append(out, c.message(c.Messages[i]))
	}
	return out, nil
}

func (t *memoryTelegram) Search(_ context.Context, ref, query string, limit int) ([]ports.TelegramMessage, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []ports.TelegramMessage
	for _, c := range t.chats {
		if ref != "" && c.Ref != ref || ref == "" && c.peer().Kind != ports.TelegramPeerUser {
			continue
		}
		for _, m := range slices.Backward(c.Messages) {
			if strings.Contains(strings.ToLower(m.Text), strings.ToLower(query)) && (limit == 0 || len(out) < limit) {
				out = append(out, c.message(m))
			}
		}
	}
	return out, nil
}

// put adds an outgoing message. The caller holds t.mu.
func (t *memoryTelegram) put(action, ref, text string, randomID int64) (ports.TelegramSent, error) {
	c, err := t.find(ref)
	if err != nil {
		return ports.TelegramSent{}, err
	}
	if t.used[randomID] {
		return ports.TelegramSent{}, ports.ErrTelegramDuplicate
	}
	t.used[randomID] = true
	m := memoryMessage{Out: true, Text: text}
	t.number(&m, time.Now())
	c.Messages = append(c.Messages, m)
	return ports.TelegramSent{MessageID: m.id, Date: m.at, PeerRef: c.Ref}, t.record(action, c.Ref, text)
}

func (t *memoryTelegram) Send(_ context.Context, s ports.TelegramSend) (ports.TelegramSent, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.put("send", s.Peer, s.Text, s.RandomID)
}

func (t *memoryTelegram) SendMedia(_ context.Context, m ports.TelegramSendMedia) (ports.TelegramSent, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.put("send_media", m.Peer, m.Path+" "+m.Caption, m.RandomID)
}

func (t *memoryTelegram) Forward(ctx context.Context, f ports.TelegramForward) ([]ports.TelegramSent, error) {
	messages, err := t.Messages(ctx, f.FromPeer, f.MessageIDs)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []ports.TelegramSent
	for i, m := range messages {
		sent, err := t.put("forward", f.ToPeer, m.Text, f.RandomIDs[i])
		if err != nil {
			return out, err
		}
		out = append(out, sent)
	}
	return out, nil
}

func (t *memoryTelegram) React(context.Context, string, int, string) error { return nil }

func (t *memoryTelegram) MarkRead(context.Context, string, int) error { return nil }

func (t *memoryTelegram) Edit(_ context.Context, ref string, id int, text string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, err := t.find(ref)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(c.Messages, func(m memoryMessage) bool { return m.id == id && m.Out })
	if i < 0 {
		return ports.ErrTelegramMessageNotFound
	}
	c.Messages[i].Text = text
	c.Messages[i].edits++
	return t.record("edit", c.Ref, text)
}

func (t *memoryTelegram) Delete(_ context.Context, ref string, ids []int, _ bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, err := t.find(ref)
	if err != nil {
		return err
	}
	c.Messages = slices.DeleteFunc(c.Messages, func(m memoryMessage) bool { return slices.Contains(ids, m.id) })
	return t.record("delete", c.Ref, strconv.Itoa(len(ids)))
}

func (t *memoryTelegram) DownloadMedia(context.Context, string, int) (string, error) {
	return "", ports.ErrTelegramNoMedia
}
