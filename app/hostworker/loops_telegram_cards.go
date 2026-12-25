package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// loopTelegramCardsDir is the directory of the loop root that keeps the Telegram actions that wait for the owner's press.
const loopTelegramCardsDir = "telegram-cards"

const (
	// telegramCardTTL is past the time a card can be pressed: an action older than it is dropped.
	telegramCardTTL = 25 * time.Hour
	// telegramCardFast is how soon after a card was shown the computer still looks for the press every telegramCardPause.
	telegramCardFast  = 10 * time.Minute
	telegramCardPause = 2 * time.Second
	telegramCardSlow  = 15 * time.Second
	// telegramCardRun bounds one pressed action with its wait for the send rate.
	telegramCardRun = 2 * time.Minute
	// telegramCardExcerpt bounds the text of a message a card quotes for a deletion or an answer; what is forwarded or changed is whole.
	telegramCardExcerpt = 500
)

// TelegramCardSink asks the server about the actions this computer keeps and brings what became of the pressed ones.
type TelegramCardSink interface {
	SyncTelegramCards(ctx context.Context, in orchv1.TelegramCardSync) (orchv1.TelegramCardAnswer, error)
}

// heldTelegram is one Telegram action exactly as the owner was shown it. The words and the file are kept on this computer alone: after the press
// the server only names the card, so it cannot change what goes out.
type heldTelegram struct {
	ID        string          `json:"id"`
	ActionKey string          `json:"actionKey"`
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args"`
	Agent     string          `json:"agent,omitempty"`
	Account   int64           `json:"account"`
	// Source, MessageIDs and Versions are the messages of Telegram the action is about, as they were shown.
	Source     string   `json:"source,omitempty"`
	MessageIDs []int    `json:"messageIds,omitempty"`
	Versions   []string `json:"versions,omitempty"`
	// Files is the directory with the copy of the file to send.
	Files string `json:"files,omitempty"`
	Text  string `json:"text"`
	At    int64  `json:"at"`
	// Started is set before the action runs: one that started and has no outcome may have reached Telegram and never runs again.
	Started bool             `json:"started,omitempty"`
	Outcome *telegramOutcome `json:"outcome,omitempty"`

	card  loopv1.TelegramCard
	title string
}

// telegramCardShown answers a write that waits for the owner: nothing was sent.
type telegramCardShown struct{ text string }

func (e *telegramCardShown) Error() string { return e.text }

func (e *telegramCardShown) answer() string {
	return telegramJSON(struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}{"waiting_for_owner", e.text})
}

// TelegramCards keeps the Telegram actions of this computer that wait for the owner's press, does each pressed one once and reports it.
type TelegramCards struct {
	client ports.TelegramClient
	dir    string
	write  func(path string, encode func() ([]byte, error)) error
	now    func() time.Time
	log    *slog.Logger
	wake   chan struct{}

	mu   sync.Mutex
	held map[string]*heldTelegram
}

func newTelegramCards(client ports.TelegramClient, dir string, write func(string, func() ([]byte, error)) error, now func() time.Time, log *slog.Logger) *TelegramCards {
	if client == nil {
		return nil
	}
	return &TelegramCards{client: client, dir: dir, write: write, now: now, log: log, wake: make(chan struct{}, 1), held: map[string]*heldTelegram{}}
}

// shown answers a call repeated in its turn whose card already waits.
func (c *TelegramCards) shown(actionKey string) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, h := range c.held {
		if h.ActionKey == actionKey {
			return &telegramCardShown{text: h.Text}
		}
	}
	return nil
}

// threadOfKey is the thread an action key names.
func threadOfKey(key string) string {
	thread, _, _ := strings.Cut(key, ":")
	return thread
}

// prepare reads from Telegram and from the disk what the call would do, so the owner sees the chat, the words and the file themselves and not the
// model's account of them. The references of the call become canonical: a @username that passes to somebody else sends nothing there.
func (c *TelegramCards) prepare(ctx context.Context, call ports.TelegramWriteCall, raw json.RawMessage, agent string) (*heldTelegram, error) {
	st, err := c.client.Status(ctx)
	if err != nil {
		return nil, err
	}
	account := telegramAccountOf(st.Self.Ref)
	if !st.LoggedIn || account == 0 {
		return nil, ports.ErrTelegramNotLoggedIn
	}
	peer, err := c.client.Resolve(ctx, call.Peer)
	if err != nil {
		return nil, err
	}
	h := &heldTelegram{ActionKey: call.ActionKey, Tool: call.Tool, Agent: agent, Account: account, At: c.now().UnixMilli(), title: peer.Title}
	if h.title == "" && peer.Username != "" {
		h.title = "@" + peer.Username
	}
	h.card = loopv1.TelegramCard{PeerRef: peer.Ref, PeerKind: string(peer.Kind), Text: call.Text}
	if peer.Username != "" {
		h.card.PeerName = "@" + peer.Username
	}
	var args map[string]json.RawMessage
	var in struct {
		MessageID  int    `json:"message_id"`
		ReplyToID  int    `json:"reply_to_id"`
		MessageIDs []int  `json:"message_ids"`
		FromPeer   string `json:"from_peer"`
		Path       string `json:"path"`
		Revoke     bool   `json:"revoke"`
	}
	if err := errors.Join(json.Unmarshal(raw, &args), json.Unmarshal(raw, &in)); err != nil {
		return nil, err
	}
	set := func(name string, value any) {
		encoded, err := json.Marshal(value)
		if err == nil {
			args[name] = encoded
		}
	}
	source, ids, whole := peer.Ref, in.MessageIDs, false
	switch call.Tool {
	case ports.TelegramToolForward:
		from, err := c.client.Resolve(ctx, in.FromPeer)
		if err != nil {
			return nil, err
		}
		source, whole = from.Ref, true
		set("from_peer", from.Ref)
		set("to_peer", peer.Ref)
	case ports.TelegramToolEdit:
		ids, whole = []int{in.MessageID}, true
		set("peer", peer.Ref)
	default:
		if in.ReplyToID != 0 {
			ids = []int{in.ReplyToID}
		}
		set("peer", peer.Ref)
	}
	h.card.Revoke, h.card.MessageCount = in.Revoke, len(ids)
	if len(ids) > 0 {
		if err := c.quote(ctx, h, source, ids, whole); err != nil {
			return nil, err
		}
	}
	if call.Tool == ports.TelegramToolSendMedia {
		if err := c.copyFile(h, in.Path); err != nil {
			c.discard(h)
			return nil, err
		}
		set("path", filepath.Join(h.Files, h.card.FileName))
	}
	if h.Args, err = json.Marshal(args); err != nil {
		c.discard(h)
		return nil, err
	}
	return h, nil
}

// quote puts the messages the action is about on the card and remembers what they said.
func (c *TelegramCards) quote(ctx context.Context, h *heldTelegram, source string, ids []int, whole bool) error {
	messages, err := c.client.Messages(ctx, source, ids)
	if err != nil {
		return err
	}
	h.Source, h.MessageIDs = source, ids
	for i, m := range messages {
		h.Versions = append(h.Versions, m.Version)
		if i >= loopv1.MaxTelegramCardMessages {
			continue
		}
		text := m.Text
		if !whole {
			text, _ = telegramTruncate(text, telegramCardExcerpt)
		}
		h.card.Messages = append(h.card.Messages, loopv1.TelegramCardMessage{From: telegramLabelOf(m.FromName), Text: text, Media: m.MediaKind, Links: m.Links})
	}
	return nil
}

// copyFile keeps the file as it is now: what goes after the press is what was shown, whatever is done to the file meanwhile.
func (c *TelegramCards) copyFile(h *heldTelegram, path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: the file cannot be read or is not a regular file", ports.ErrTelegramInvalidInput)
	}
	sum := sha256.Sum256([]byte(h.ActionKey))
	h.Files = filepath.Join(c.dir, "files", hex.EncodeToString(sum[:16]))
	if err := os.MkdirAll(h.Files, 0o700); err != nil {
		return err
	}
	from, err := os.Open(path) //nolint:gosec // the file the owner's assistant was asked to send
	if err != nil {
		return err
	}
	defer from.Close() //nolint:errcheck // read-only handle
	h.card.FileName, h.card.FilePath = filepath.Base(path), path
	to, err := os.OpenFile(filepath.Join(h.Files, h.card.FileName), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h.card.FileSize, err = io.Copy(to, from)
	return errors.Join(err, to.Close())
}

// hold keeps a shown action. A card this computer could not keep is never done: its press finds no answer and the owner is told so.
func (c *TelegramCards) hold(ctx context.Context, h *heldTelegram, receipt loopv1.ActReceipt) error {
	h.ID, h.Text = receipt.TelegramCardID, receipt.Text
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.save(h); err != nil {
		c.log.WarnContext(ctx, "telegram card not kept", slog.String("card", h.ID), slog.Any("error", err))
		return errors.New("nothing was sent: this computer could not keep the action. The card in the chat will not work, tell the owner")
	}
	c.held[h.ID] = h
	c.poke()
	return &telegramCardShown{text: h.Text}
}

func (c *TelegramCards) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *TelegramCards) path(id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(c.dir, hex.EncodeToString(sum[:])+".json")
}

// save writes the entry durably. Caller holds c.mu.
func (c *TelegramCards) save(h *heldTelegram) error {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	return c.write(c.path(h.ID), func() ([]byte, error) { return json.Marshal(h) })
}

// discard removes the file copy of an action that is not kept.
func (c *TelegramCards) discard(h *heldTelegram) {
	if h != nil && h.Files != "" {
		_ = os.RemoveAll(h.Files)
	}
}

// drop forgets the actions. Caller holds c.mu.
func (c *TelegramCards) drop(ids ...string) {
	for _, id := range ids {
		if h := c.held[id]; h != nil {
			c.discard(h)
			_ = os.Remove(c.path(id))
			delete(c.held, id)
		}
	}
}

// recover reads the actions of the previous run. One that had started and has no outcome may have reached Telegram: it is unknown.
func (c *TelegramCards) recover(ctx context.Context) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.dir, e.Name()))
		var h heldTelegram
		if err != nil || json.Unmarshal(raw, &h) != nil || h.ID == "" || c.path(h.ID) != filepath.Join(c.dir, e.Name()) {
			c.log.WarnContext(ctx, "telegram card entry invalid", slog.String("entry", e.Name()))
			continue
		}
		if h.Started && h.Outcome == nil {
			h.Outcome = &telegramOutcome{Status: ports.TelegramWriteUnknown}
		}
		c.held[h.ID] = &h
	}
}

// Run asks the server about the kept actions until ctx ends, does each pressed one once and reports it. Without a kept action it asks nothing.
func (c *TelegramCards) Run(ctx context.Context, sink TelegramCardSink) {
	if c == nil || sink == nil {
		return
	}
	c.recover(ctx)
	for ctx.Err() == nil {
		request, pause := c.request()
		if pause == 0 {
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
				continue
			}
		}
		call, cancel := context.WithTimeout(ctx, telegramWatchCall)
		answer, err := sink.SyncTelegramCards(call, request)
		cancel()
		if err != nil {
			c.log.DebugContext(ctx, "telegram cards sync failed", slog.Any("error", err))
			if !sleep(ctx, telegramCardSlow) {
				return
			}
			continue
		}
		c.mu.Lock()
		for _, r := range request.Results {
			c.drop(r.ID)
		}
		c.drop(answer.Gone...)
		c.mu.Unlock()
		done := false
		for _, id := range answer.Do {
			done = c.do(ctx, id) || done
		}
		if done {
			continue // the owner waits for the outcome
		}
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		case <-time.After(pause):
		}
	}
}

// request is what the next sync asks and how long after it the following one comes; zero when nothing is kept.
func (c *TelegramCards) request() (orchv1.TelegramCardSync, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	var in orchv1.TelegramCardSync
	pause := time.Duration(0)
	kept := make([]*heldTelegram, 0, len(c.held))
	for id, h := range c.held {
		if h.Outcome == nil && now.Sub(time.UnixMilli(h.At)) > telegramCardTTL {
			c.drop(id)
			continue
		}
		kept = append(kept, h)
	}
	// The newest come first when there are more than one sync takes.
	slices.SortFunc(kept, func(a, b *heldTelegram) int { return int(b.At - a.At) })
	for _, h := range kept {
		switch {
		case h.Outcome != nil && len(in.Results) < orchv1.MaxTelegramCardSync:
			in.Results = append(in.Results, telegramCardResult(h))
			pause = telegramCardPause
		case h.Outcome == nil && len(in.Held) < orchv1.MaxTelegramCardSync:
			in.Held = append(in.Held, h.ID)
			if now.Sub(time.UnixMilli(h.At)) < telegramCardFast {
				pause = telegramCardPause
			}
		}
	}
	if pause == 0 && len(in.Held) > 0 {
		pause = telegramCardSlow
	}
	return in, pause
}

func telegramCardResult(h *heldTelegram) orchv1.TelegramCardResult {
	out := orchv1.TelegramCardResult{ID: h.ID, Outcome: orchv1.TelegramCardUnknown}
	switch h.Outcome.Status {
	case ports.TelegramWriteConfirmed:
		out.Outcome = orchv1.TelegramCardSent
	case ports.TelegramWriteFailed:
		out.Outcome, out.Problem = orchv1.TelegramCardFailed, h.Outcome.Code
	case ports.TelegramWriteUnknown:
	}
	return out
}

// do runs one pressed action. It reports whether there is an outcome to bring.
func (c *TelegramCards) do(ctx context.Context, id string) bool {
	c.mu.Lock()
	h := c.held[id]
	if h == nil || h.Started || h.Outcome != nil {
		c.mu.Unlock()
		return h != nil
	}
	h.Started = true
	if err := c.save(h); err != nil {
		h.Started = false
		c.mu.Unlock()
		c.log.WarnContext(ctx, "telegram card not started", slog.String("card", id), slog.Any("error", err))
		return false
	}
	c.mu.Unlock()
	run, cancel := context.WithTimeout(ctx, telegramCardRun)
	defer cancel()
	outcome := c.changed(run, h)
	if outcome == nil {
		gate := &telegramCardGate{id: id}
		tools := NewTelegramTools(c.client, gate).WithAgent(h.Agent).WithAccount(h.Account)
		_, err := tools.write(run, h.Tool, id, id, h.Args)
		if outcome = gate.outcome; outcome == nil {
			// The gate was never asked for a report, so nothing went out.
			outcome = &telegramOutcome{Status: ports.TelegramWriteFailed, Code: telegramFailureCode(err)}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	h.Outcome = outcome
	if err := c.save(h); err != nil {
		c.log.WarnContext(ctx, "telegram card outcome not kept", slog.String("card", id), slog.Any("error", err))
	}
	return true
}

// changed refuses an action about messages that no longer say what the owner was shown: another person can edit theirs after the card appeared.
func (c *TelegramCards) changed(ctx context.Context, h *heldTelegram) *telegramOutcome {
	if len(h.MessageIDs) == 0 {
		return nil
	}
	messages, err := c.client.Messages(ctx, h.Source, h.MessageIDs)
	if err != nil {
		return &telegramOutcome{Status: ports.TelegramWriteFailed, Code: telegramFailureCode(err)}
	}
	for i, m := range messages {
		if i >= len(h.Versions) || m.Version != h.Versions[i] {
			return &telegramOutcome{Status: ports.TelegramWriteFailed, Code: "message_changed"}
		}
	}
	return nil
}

// telegramCardGate is the write gate of one pressed action: the press is the grant, and its random id comes from the card, so Telegram drops a
// repeat.
type telegramCardGate struct {
	id      string
	outcome *telegramOutcome
}

func (g *telegramCardGate) Authorize(context.Context, ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	return ports.TelegramWriteGrant{GrantID: g.id, RandomID: loopv1.TelegramRandomID(g.id)}, nil
}

func (g *telegramCardGate) Report(_ context.Context, _ ports.TelegramWriteGrant, receipt ports.TelegramWriteReceipt) error {
	g.outcome = telegramOutcomeOf(receipt)
	return nil
}
