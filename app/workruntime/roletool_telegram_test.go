package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// telegramWriteStore serves one state of a work to the authority of a Telegram write, or the failure of the store.
type telegramWriteStore struct {
	workstate.Store
	state work.State
	err   error
}

func (s telegramWriteStore) Load(_ context.Context, _ string) (work.State, error) {
	return s.state, s.err
}

// telegramWriteAudience answers the exchange audience of the work: the owner's personal conversation, or another audience.
type telegramWriteAudience struct{ personal bool }

func (a telegramWriteAudience) ExchangeAudience(_ context.Context, ids ...string) ([]workbridgev1.ExchangeAudience, error) {
	return []workbridgev1.ExchangeAudience{{WorkID: ids[0], Version: 1, Outcome: workbridgev1.ExchangeAudienceAllowed, PersonalConversation: a.personal}}, nil
}

func telegramWriteState() work.State {
	return work.State{
		Work: work.Work{ID: "work", OwnerID: "owner"},
		Items: []work.Item{
			{ID: "assignment", SourceMessageID: "message"},
			{ID: "part", ParentID: "assignment"},
			{ID: "other", SourceMessageID: "other-message"},
		},
		Messages: []work.Message{
			{ID: "message", AuthorID: "owner", ItemID: "assignment", Text: "в телеге в личке отвечай за меня Никите, пиши от моего имени, но помечай, что это ты"},
			{ID: "other-message", AuthorID: "another-person", ItemID: "other", Text: "send it"},
		},
	}
}

func telegramWrite(tool, item, requestID, text string) TelegramWriteRequest {
	return TelegramWriteRequest{WorkID: "work", ItemID: item, Tool: tool, RequestID: requestID, Recipient: "Andrea Rossini", Text: text}
}

// The owner's ordinary request is the authority for a write of the agent; the core reads no template from it (D-187 item 2).
func TestTelegramWriteServesTheOwnersAssignmentWhateverItsWords(t *testing.T) {
	uc := &RoleToolCalls{store: telegramWriteStore{state: telegramWriteState()}, audience: telegramWriteAudience{personal: true}}
	first, ok, err := uc.AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "assignment", "reply-1", "Привет! Да, вечером удобно."))
	if err != nil || !ok || first == "" || first == "reply-1" {
		t.Fatalf("the owner's assignment did not admit the agent's own write: %q %v %v", first, ok, err)
	}
	if again, ok, _ := uc.AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "assignment", "reply-1", "Привет! Да, вечером удобно.")); !ok || again != first {
		t.Fatal("a repeated request of the agent is not the same write")
	}
	if second, ok, _ := uc.AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "assignment", "reply-2", "Договорились.")); !ok || second == first {
		t.Fatal("a second reply within the same assignment was refused or merged with the first")
	}
	if delegated, ok, _ := uc.AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "part", "reply-1", "Привет")); !ok || delegated == first {
		t.Fatal("a part handed out under the owner's assignment lost its authority")
	}
	if _, ok, _ := uc.AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "other", "reply-1", "Привет")); ok {
		t.Fatal("another person's message authorized a write")
	}
}

// Every write needs its request and its recipient; a write that carries words needs them too; a tool outside the write set is refused.
func TestTelegramWriteRequiresRequestRecipientAndWordsPerTool(t *testing.T) {
	uc := &RoleToolCalls{store: telegramWriteStore{state: telegramWriteState()}, audience: telegramWriteAudience{personal: true}}
	refused := []struct {
		name string
		req  TelegramWriteRequest
	}{
		{"no request id", telegramWrite("telegram_react", "assignment", "", "")},
		{"no recipient", func() TelegramWriteRequest {
			r := telegramWrite("telegram_delete", "assignment", "r-1", "")
			r.Recipient = ""
			return r
		}()},
		{"send without text", telegramWrite("telegram_send", "assignment", "r-1", "")},
		{"reply without text", telegramWrite("telegram_reply", "assignment", "r-1", "")},
		{"edit without text", telegramWrite("telegram_edit", "assignment", "r-1", "")},
		{"no tool", telegramWrite("", "assignment", "r-1", "Привет")},
		{"a read tool", telegramWrite("telegram_history", "assignment", "r-1", "")},
		{"a bare name", telegramWrite("send", "assignment", "r-1", "Привет")},
	}
	for _, tc := range refused {
		if _, ok, err := uc.AuthorizeTelegramWrite(t.Context(), tc.req); ok || err != nil {
			t.Fatalf("%s was admitted: %v %v", tc.name, ok, err)
		}
	}
	admitted := []TelegramWriteRequest{
		telegramWrite("telegram_react", "assignment", "r-1", ""),
		telegramWrite("telegram_forward", "assignment", "r-1", ""),
		telegramWrite("telegram_delete", "assignment", "r-1", ""),
		telegramWrite("telegram_send_media", "assignment", "r-1", ""),
	}
	for _, req := range admitted {
		if _, ok, err := uc.AuthorizeTelegramWrite(t.Context(), req); !ok || err != nil {
			t.Fatalf("%s without words was refused: %v %v", req.Tool, ok, err)
		}
	}
}

// A write is admitted only in the owner's personal conversation: a work with another audience, or none, gets no authority.
func TestTelegramWriteNeedsTheOwnersPrivateWork(t *testing.T) {
	if _, ok, err := (&RoleToolCalls{store: telegramWriteStore{state: telegramWriteState()}, audience: telegramWriteAudience{personal: false}}).AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "assignment", "reply-1", "Привет")); ok || err != nil {
		t.Fatalf("a shared work admitted the write: %v %v", ok, err)
	}
	if _, ok, err := (&RoleToolCalls{store: telegramWriteStore{state: telegramWriteState()}}).AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "assignment", "reply-1", "Привет")); ok || err != nil {
		t.Fatalf("a work without an audience admitted the write: %v %v", ok, err)
	}
}

// A store that cannot load the work refuses the write with its error, never with an authority.
func TestTelegramWriteReturnsTheStoreError(t *testing.T) {
	failure := errors.New("work.db unavailable")
	uc := &RoleToolCalls{store: telegramWriteStore{err: failure}, audience: telegramWriteAudience{personal: true}}
	if _, ok, err := uc.AuthorizeTelegramWrite(t.Context(), telegramWrite("telegram_send", "assignment", "reply-1", "Привет")); ok || !errors.Is(err, failure) {
		t.Fatalf("the store failure was not returned: %v %v", ok, err)
	}
}
