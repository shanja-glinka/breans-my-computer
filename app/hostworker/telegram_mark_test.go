package hostworker

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The text the gate is told to show of a signed send is the text the chat gets, signature included (D-194 item 1).
func TestSignedSendShowsTheSignedTextTheChatGets(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	args := json.RawMessage(`{"peer":"me","text":"hi","sign":true}`)
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "thread:turn:1", args); err != nil {
		t.Fatal(err)
	}
	if len(client.sendCalls) != 1 || len(gate.calls) != 1 {
		t.Fatalf("sends %d and grants %d, want one of each", len(client.sendCalls), len(gate.calls))
	}
	sent := client.sendCalls[0].Text
	if sent == "hi" || !strings.HasPrefix(sent, "hi") {
		t.Fatalf("the chat got %q, want the text with the signature", sent)
	}
	if gate.calls[0].Text != sent {
		t.Fatalf("the mark shows %q, want the text the chat got %q", gate.calls[0].Text, sent)
	}
}

// The text the gate is told to show of an edit is the edited text as the chat gets it, with the signature the host adds.
func TestSignedEditShowsTheEditedTextAsSent(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	args := json.RawMessage(`{"peer":"me","message_id":5,"text":"new text","sign":true}`)
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolEdit, "thread:turn:1", args); err != nil {
		t.Fatal(err)
	}
	if len(client.editCalls) != 1 || len(gate.calls) != 1 {
		t.Fatalf("edits %d and grants %d, want one of each", len(client.editCalls), len(gate.calls))
	}
	if gate.calls[0].Text != client.editCalls[0] || !strings.HasPrefix(client.editCalls[0], "new text") {
		t.Fatalf("the mark shows %q, want the edited text the chat got %q", gate.calls[0].Text, client.editCalls[0])
	}
}

// A chat's name the host read reaches the gate, so the mark can show the chat as Telegram names it.
func TestWriteCarriesTheNameTheChatHasInTelegram(t *testing.T) {
	client, gate := tgConnected(), &tgFakeGate{}
	client.resolved = map[string]ports.TelegramPeer{"user:1": {Ref: "user:1", Title: "Andrea Rossini"}}
	args := json.RawMessage(`{"peer":"user:1","text":"hi"}`)
	if _, err := NewTelegramTools(client, gate).Call(t.Context(), ports.TelegramToolSend, "thread:turn:1", args); err != nil {
		t.Fatal(err)
	}
	if len(gate.calls) != 1 || gate.calls[0].PeerTitle != "Andrea Rossini" {
		t.Fatalf("the gate got the chat name %+v, want Andrea Rossini", gate.calls)
	}
}

// A NUL in a text is refused with the reason and the way out before any grant is asked for, so nothing is sent or recorded.
func TestNULInTheTextIsRefusedBeforeAnyGrant(t *testing.T) {
	cases := []struct{ tool, args string }{
		{ports.TelegramToolSend, `{"peer":"me","text":"a\u0000b"}`},
		{ports.TelegramToolReply, `{"peer":"me","reply_to_id":3,"text":"a\u0000b"}`},
		{ports.TelegramToolEdit, `{"peer":"me","message_id":5,"text":"a\u0000b"}`},
		{ports.TelegramToolSendMedia, `{"peer":"me","path":"/tmp/x.jpg","caption":"a\u0000b"}`},
		{ports.TelegramToolReact, `{"peer":"me","message_id":5,"emoji":"\u0000"}`},
	}
	for _, c := range cases {
		client, gate := tgConnected(), &tgFakeGate{}
		_, err := NewTelegramTools(client, gate).Call(t.Context(), c.tool, "thread:turn:1", json.RawMessage(c.args))
		if !errors.Is(err, ports.ErrTelegramInvalidInput) {
			t.Fatalf("%s: err %v, want an invalid input refusal", c.tool, err)
		}
		if !strings.Contains(err.Error(), "remove the control characters from the") {
			t.Fatalf("%s: the refusal %q does not say what to do", c.tool, err)
		}
		sent := len(client.sendCalls) + len(client.editCalls) + len(client.mediaCalls) + len(client.reactCalls)
		if len(gate.calls) != 0 || sent != 0 {
			t.Fatalf("%s reached the gate (%d grants) or Telegram (%d calls)", c.tool, len(gate.calls), sent)
		}
	}
}
