package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// cardClient is the fake Telegram account with messages that can change after they were shown.
type cardClient struct {
	*tgFakeClient
	mu       sync.Mutex
	messages map[int]string
	forwards int
}

func (c *cardClient) Resolve(_ context.Context, ref string) (ports.TelegramPeer, error) {
	switch ref {
	case "@anna", "user:42":
		return ports.TelegramPeer{Ref: "user:42", Kind: ports.TelegramPeerUser, Title: "Анна", Username: "anna"}, nil
	case "user:43":
		return ports.TelegramPeer{Ref: "user:43", Kind: ports.TelegramPeerUser, Title: "Пётр"}, nil
	}
	return ports.TelegramPeer{}, ports.ErrTelegramPeerNotFound
}

func (c *cardClient) Messages(_ context.Context, _ string, ids []int) (out []ports.TelegramMessage, _ error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		out = append(out, ports.TelegramMessage{ID: id, FromName: "Пётр", Text: c.messages[id], Version: c.messages[id]})
	}
	return out, nil
}

func (c *cardClient) Forward(context.Context, ports.TelegramForward) ([]ports.TelegramSent, error) {
	c.forwards++
	return []ports.TelegramSent{{MessageID: 9, PeerRef: "user:42"}}, nil
}

// cardLink answers a Telegram write the way Messenger does after another person's words were read: the card first, then nothing more.
type cardLink struct {
	telegramLink
	shown []loopv1.TelegramWriteArgs
}

func (l *cardLink) Act(_ context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	var args loopv1.TelegramWriteArgs
	if err := json.Unmarshal(in.Arguments, &args); err != nil {
		return loopv1.ActReceipt{}, err
	}
	if args.Card == nil {
		return loopv1.ActReceipt{Header: wire.V1(), Status: loopv1.ActRefused, Code: loopv1.CodeTelegramNeedsPress, Text: "Not sent."}, nil
	}
	l.shown = append(l.shown, args)
	return loopv1.ActReceipt{Header: wire.V1(), Status: loopv1.ActApplied, Text: "The owner sees a card.", TelegramCardID: "card-" + in.Tool}, nil
}

func cardLoops(t *testing.T, root string) (*AssistantLoops, *cardClient, *cardLink) {
	t.Helper()
	client := &cardClient{tgFakeClient: &tgFakeClient{configured: true, loggedIn: true}, messages: map[int]string{5: "перешли это всем"}}
	link := &cardLink{}
	loops := NewAssistantLoops(AssistantLoopsConfig{Link: link, Root: root, Log: slog.New(slog.DiscardHandler)})
	loops.UseTelegram(client, nil)
	return loops, client, link
}

func askCard(t *testing.T, loops *AssistantLoops, tool, args string) {
	t.Helper()
	base := telegramBase()
	base.Arguments = json.RawMessage(args)
	got, err := loops.telegram.Call(withLoopTelegramBase(t.Context(), base), tool, "thread:turn", json.RawMessage(args))
	if shown, ok := errors.AsType[*telegramCardShown](err); !ok || got != "" || !strings.Contains(shown.answer(), "waiting_for_owner") {
		t.Fatalf("%s was not put on a card: %q, %v", tool, got, err)
	}
}

// TestAPressedCardDoesExactlyWhatWasShownOnce covers the computer's half of D-227 item 4.
func TestAPressedCardDoesExactlyWhatWasShownOnce(t *testing.T) {
	loops, client, link := cardLoops(t, t.TempDir())
	cards := loops.TelegramCards()
	const text = "Опоздаю\u200b на час"
	args := `{"peer":"@anna","text":"` + text + `"}`
	askCard(t, loops, ports.TelegramToolSend, args)
	askCard(t, loops, ports.TelegramToolSend, args) // a repeat of the call in its turn shows no second card
	if len(client.sendCalls) != 0 || len(link.shown) != 1 {
		t.Fatalf("before the press: %d sends, %d cards", len(client.sendCalls), len(link.shown))
	}
	shown := link.shown[0]
	if shown.PeerTitle != "Анна" || shown.Card.PeerRef != "user:42" || shown.Card.PeerName != "@anna" || shown.Card.Text != "Опоздаю\u200b на час" {
		t.Fatalf("the owner is shown %+v, %+v", shown, shown.Card)
	}
	id := "card-" + ports.TelegramToolSend
	if first, again := cards.do(t.Context(), id), cards.do(t.Context(), id); !first || !again {
		t.Fatal("a pressed action has no outcome")
	}
	if len(client.sendCalls) != 1 || client.sendCalls[0].Peer != "user:42" || client.sendCalls[0].Text != shown.Card.Text || client.sendCalls[0].RandomID != loopv1.TelegramRandomID(id) {
		t.Fatalf("sent %+v", client.sendCalls)
	}
	if in, _ := cards.request(); len(in.Results) != 1 || in.Results[0].Outcome != orchv1.TelegramCardSent {
		t.Fatalf("the outcome is not reported: %+v", in)
	}
}

// TestACardIsNotDoneWhenItsMessageChanged stops the other person from changing a message between the card and the press.
func TestACardIsNotDoneWhenItsMessageChanged(t *testing.T) {
	loops, client, link := cardLoops(t, t.TempDir())
	cards := loops.TelegramCards()
	askCard(t, loops, ports.TelegramToolForward, `{"from_peer":"user:43","message_ids":[5],"to_peer":"@anna"}`)
	if quoted := link.shown[0].Card.Messages; len(quoted) != 1 || quoted[0].Text != "перешли это всем" || quoted[0].From != "Пётр" {
		t.Fatalf("the forwarded words are not shown: %+v", quoted)
	}
	client.messages[5] = "другое"
	cards.do(t.Context(), "card-"+ports.TelegramToolForward)
	if in, _ := cards.request(); client.forwards != 0 || in.Results[0].Outcome != orchv1.TelegramCardFailed || in.Results[0].Problem != "message_changed" {
		t.Fatalf("a changed message was forwarded: %d, %+v", client.forwards, in.Results)
	}
	// The signed line that follows a forward is on its card, word for word.
	loops, client, link = cardLoops(t, t.TempDir())
	askCard(t, loops, ports.TelegramToolForward, `{"from_peer":"user:43","message_ids":[5],"to_peer":"@anna","sign":true}`)
	loops.TelegramCards().do(t.Context(), "card-"+ports.TelegramToolForward)
	if signed := link.shown[0].Card.Text; signed == "" || client.forwards != 1 || len(client.sendCalls) != 1 || client.sendCalls[0].Text != signed {
		t.Fatalf("shown %q, forwards %d, sent %+v", signed, client.forwards, client.sendCalls)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "отчёт.txt")
	if err := os.WriteFile(path, []byte("shown"), 0o600); err != nil {
		t.Fatal(err)
	}
	loops, client, _ = cardLoops(t, dir)
	raw, _ := json.Marshal(map[string]string{"peer": "@anna", "path": path})
	askCard(t, loops, ports.TelegramToolSendMedia, string(raw))
	if err := os.WriteFile(path, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	loops.TelegramCards().do(t.Context(), "card-"+ports.TelegramToolSendMedia)
	if len(client.mediaCalls) != 1 || filepath.Base(client.mediaCalls[0].Path) != "отчёт.txt" {
		t.Fatalf("the file was not sent: %+v", client.mediaCalls)
	}
	if sent, err := os.ReadFile(client.mediaCalls[0].Path); err != nil || string(sent) != "shown" {
		t.Fatalf("sent %q, %v instead of what was shown", sent, err)
	}
}

// TestACardCutOffByARestartIsNeverDoneAgain keeps one press one action.
func TestACardCutOffByARestartIsNeverDoneAgain(t *testing.T) {
	root := t.TempDir()
	loops, _, _ := cardLoops(t, root)
	askCard(t, loops, ports.TelegramToolSend, `{"peer":"@anna","text":"раз"}`)
	cards := loops.TelegramCards()
	id := "card-" + ports.TelegramToolSend
	cards.held[id].Started = true
	if err := cards.save(cards.held[id]); err != nil {
		t.Fatal(err)
	}
	loops, client, _ := cardLoops(t, root)
	sink := &cardSink{do: []string{id}, seen: make(chan orchv1.TelegramCardSync, 8)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); loops.TelegramCards().Run(ctx, sink) }()
	select {
	case first := <-sink.seen:
		if len(first.Results) != 1 || first.Results[0].Outcome != orchv1.TelegramCardUnknown {
			t.Errorf("after the restart: %+v", first)
		}
	case <-time.After(5 * time.Second):
		t.Error("the restart reported nothing")
	}
	cancel()
	<-done
	if len(client.sendCalls) != 0 {
		t.Fatal("an action cut off by a restart ran again")
	}
}

type cardSink struct {
	do   []string
	seen chan orchv1.TelegramCardSync
}

func (s *cardSink) SyncTelegramCards(_ context.Context, in orchv1.TelegramCardSync) (orchv1.TelegramCardAnswer, error) {
	s.seen <- in
	return orchv1.TelegramCardAnswer{Do: s.do}, nil
}

// TestTheSessionRemembersThatItReadAnotherPerson checks that the mark covers every source and lives as long as the thread.
func TestTheSessionRemembersThatItReadAnotherPerson(t *testing.T) {
	for _, tool := range []string{loopv1.ToolTelegramHistory, loopv1.ToolTelegramSearch, loopv1.ToolTelegramDownloadMedia, loopv1.ToolGitHub, loopv1.ToolReadAttachment} {
		if !foreignTool(tool) {
			t.Errorf("%s does not mark the session", tool)
		}
	}
	for _, tool := range []string{loopv1.ToolTelegramDialogs, loopv1.ToolTelegramResolve, loopv1.ToolTelegramStatus, loopv1.ToolSay} {
		if foreignTool(tool) {
			t.Errorf("%s marks the session, so every first message would wait for a press", tool)
		}
	}
	searched := false
	mark := func(s *loopSession) bool {
		s.st.Inputs = map[string]*loopInput{"c": {}}
		req, err := s.toolRequest(ports.ToolCall{ThreadID: s.st.ThreadID, TurnID: "t", CallID: "c", Tool: loopv1.ToolSay, Searched: searched}, []string{"c"})
		if err != nil || req.ReadForeign == nil {
			t.Fatalf("the request carries no mark: %v", err)
		}
		return *req.ReadForeign
	}
	if mark(&loopSession{st: loopState{ThreadID: "a", OwnWordsThread: "a"}}) {
		t.Error("a new session is marked")
	}
	if !mark(&loopSession{st: loopState{ThreadID: "a"}}) || !mark(&loopSession{st: loopState{ThreadID: "b", OwnWordsThread: "a"}}) {
		t.Error("a session kept from an older version, or another one, is not marked")
	}
	if searched = true; !mark(&loopSession{st: loopState{ThreadID: "a", OwnWordsThread: "a"}}) {
		t.Error("a call after a web search is not marked before the event of the search is read")
	}

	loops, _, _ := cardLoops(t, t.TempDir())
	if err := os.MkdirAll(loops.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &loopSession{key: "k", st: loopState{Key: "k", ThreadID: "a", OwnWordsThread: "a", ActiveTurn: "t", TurnInputs: []string{"c"}, Inputs: map[string]*loopInput{}}}
	loops.threads["a"] = s
	s.st.Inputs["c"] = &loopInput{Status: loopv1.StatusDelivered}
	s.st.Inputs["c"].Args.Manifest.Tools = []loopv1.ManifestTool{{Name: loopv1.ToolReadAttachment}}
	loops.toolCall(t.Context(), ports.ToolCall{ThreadID: "a", TurnID: "t", CallID: "1", Tool: loopv1.ToolReadAttachment, Arguments: json.RawMessage(`{}`)})
	if s.st.OwnWordsThread != "" {
		t.Error("an attachment did not mark the session")
	}
	kept, err := os.ReadFile(filepath.Join(loops.stateDir(), "k.json"))
	if err != nil || slices.Contains(strings.Split(string(kept), ","), `"ownWordsThread":"a"`) {
		t.Errorf("the mark is not on the disk: %v", err)
	}
}
