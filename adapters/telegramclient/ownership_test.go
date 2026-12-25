package telegramclient

import (
	"context"
	"errors"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// ownCall records what a fake account was asked, in order.
type ownCall struct {
	reads  []string
	writes []string
}

// ownAccount answers the reads of ownMessages with msgs and records every call that changes a chat.
func ownAccount(rec *ownCall, msgs []tg.MessageClass) fakeInvoker {
	return func(input bin.Encoder, output bin.Decoder) error {
		switch input.(type) {
		case *tg.MessagesGetMessagesRequest:
			rec.reads = append(rec.reads, "messages.getMessages")
			output.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{Messages: msgs}
		case *tg.ChannelsGetMessagesRequest:
			rec.reads = append(rec.reads, "channels.getMessages")
			output.(*tg.MessagesMessagesBox).Messages = &tg.MessagesChannelMessages{Messages: msgs}
		case *tg.MessagesEditMessageRequest:
			rec.writes = append(rec.writes, "messages.editMessage")
			output.(*tg.UpdatesBox).Updates = &tg.Updates{}
		case *tg.MessagesDeleteMessagesRequest:
			rec.writes = append(rec.writes, "messages.deleteMessages")
			*output.(*tg.MessagesAffectedMessages) = tg.MessagesAffectedMessages{}
		case *tg.ChannelsDeleteMessagesRequest:
			rec.writes = append(rec.writes, "channels.deleteMessages")
			*output.(*tg.MessagesAffectedMessages) = tg.MessagesAffectedMessages{}
		default:
			return errors.New("unexpected request")
		}
		return nil
	}
}

func ownConn(inv fakeInvoker) *conn {
	cn := newTestConn(inv)
	cn.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}, &tg.User{ID: 6, AccessHash: 8}}, []tg.ChatClass{&tg.Channel{ID: 100, AccessHash: 7, Title: "News"}})
	return cn
}

func ownMessage(id int, out bool, peer tg.PeerClass) tg.MessageClass {
	return &tg.Message{ID: id, Out: out, PeerID: peer, Message: "text"}
}

func TestEditChangesOnlyAMessageOfTheChatTheAccountSent(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		msgs    []tg.MessageClass
		wantErr error
		wantRPC bool
	}{
		{name: "own message in the chat", msgs: []tg.MessageClass{ownMessage(10, true, &tg.PeerUser{UserID: 5})}, wantRPC: true},
		{name: "a message of the other side", msgs: []tg.MessageClass{ownMessage(10, false, &tg.PeerUser{UserID: 5})}, wantErr: orchestration.ErrTelegramForbidden},
		{name: "an own message of another chat", msgs: []tg.MessageClass{ownMessage(10, true, &tg.PeerUser{UserID: 6})}, wantErr: orchestration.ErrTelegramForbidden},
		{name: "a message that does not exist", msgs: []tg.MessageClass{&tg.MessageEmpty{ID: 10}}, wantErr: orchestration.ErrTelegramMessageNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rec ownCall
			cn := ownConn(ownAccount(&rec, tc.msgs))
			err := cn.edit(ctx, "user:5", 10, "new")
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) || tc.wantErr == nil && err != nil {
				t.Fatalf("edit: want %v, got %v", tc.wantErr, err)
			}
			if got := len(rec.writes) == 1; got != tc.wantRPC {
				t.Errorf("edit reached Telegram: %v, want %v (calls %+v)", got, tc.wantRPC, rec)
			}
			if len(rec.reads) != 1 {
				t.Errorf("the message must be read before it is changed: %+v", rec)
			}
		})
	}
}

func TestDeleteProvesEveryIDBeforeTheCallThatNamesNoPeer(t *testing.T) {
	ctx := context.Background()
	var rec ownCall
	cn := ownConn(ownAccount(&rec, []tg.MessageClass{ownMessage(10, true, &tg.PeerUser{UserID: 5}), ownMessage(11, false, &tg.PeerUser{UserID: 5})}))
	if err := cn.remove(ctx, "user:5", []int{10, 11}, true); !errors.Is(err, orchestration.ErrTelegramForbidden) {
		t.Fatalf("one foreign id must refuse the whole call: %v", err)
	}
	if len(rec.writes) != 0 {
		t.Errorf("nothing may be deleted when one id fails: %+v", rec)
	}
	rec = ownCall{}
	cn = ownConn(ownAccount(&rec, []tg.MessageClass{ownMessage(10, true, &tg.PeerUser{UserID: 5}), ownMessage(11, true, &tg.PeerUser{UserID: 5})}))
	if err := cn.remove(ctx, "user:5", []int{10, 11}, true); err != nil {
		t.Fatalf("remove own messages: %v", err)
	}
	if len(rec.reads) != 1 || rec.reads[0] != "messages.getMessages" || len(rec.writes) != 1 || rec.writes[0] != "messages.deleteMessages" {
		t.Errorf("calls: %+v", rec)
	}
}

func TestDeleteInAChannelNeverRemovesAnotherAdminsPost(t *testing.T) {
	ctx := context.Background()
	var rec ownCall
	cn := ownConn(ownAccount(&rec, []tg.MessageClass{ownMessage(20, false, &tg.PeerChannel{ChannelID: 100})}))
	if err := cn.remove(ctx, "channel:100", []int{20}, false); !errors.Is(err, orchestration.ErrTelegramForbidden) {
		t.Fatalf("another's post: %v", err)
	}
	if len(rec.writes) != 0 || len(rec.reads) != 1 || rec.reads[0] != "channels.getMessages" {
		t.Errorf("calls: %+v", rec)
	}
	rec = ownCall{}
	cn = ownConn(ownAccount(&rec, []tg.MessageClass{ownMessage(20, true, &tg.PeerChannel{ChannelID: 100})}))
	if err := cn.remove(ctx, "channel:100", []int{20}, false); err != nil {
		t.Fatalf("own post: %v", err)
	}
	if len(rec.writes) != 1 || rec.writes[0] != "channels.deleteMessages" {
		t.Errorf("calls: %+v", rec)
	}
}

func TestSearchWithoutAPeerReadsPersonalChatsOnly(t *testing.T) {
	var global *tg.MessagesSearchGlobalRequest
	cn := newTestConn(func(input bin.Encoder, output bin.Decoder) error {
		req, ok := input.(*tg.MessagesSearchGlobalRequest)
		if !ok {
			t.Fatalf("unexpected request %T", input)
		}
		global = req
		output.(*tg.MessagesMessagesBox).Messages = &tg.MessagesMessages{}
		return nil
	})
	if _, err := cn.search(context.Background(), "", "invoice", 5); err != nil {
		t.Fatalf("search: %v", err)
	}
	if global == nil || !global.UsersOnly || global.GroupsOnly || global.BroadcastsOnly {
		t.Errorf("a search without a peer must cover personal chats only: %+v", global)
	}
}

func TestDialogKindsDefaultToPersonalChats(t *testing.T) {
	if got := dialogKinds(nil); len(got) != 1 || got[0] != orchestration.TelegramPeerUser {
		t.Errorf("no kinds: %v", got)
	}
	named := []orchestration.TelegramPeerKind{orchestration.TelegramPeerChannel}
	if got := dialogKinds(named); len(got) != 1 || got[0] != orchestration.TelegramPeerChannel {
		t.Errorf("named kinds must stay: %v", got)
	}
}
