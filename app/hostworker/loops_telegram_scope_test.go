package hostworker

import (
	"encoding/json"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestARunOfATelegramDialogReadsAndWritesOnlyItsChat(t *testing.T) {
	call := func(tool, args string) ports.ToolCall {
		return ports.ToolCall{Tool: tool, Arguments: json.RawMessage(args)}
	}
	cases := []struct {
		call    ports.ToolCall
		allowed bool
	}{
		{call(loopv1.ToolTelegramReply, `{"peer":"user:42","reply_to_id":5,"text":"ok"}`), true},
		{call(loopv1.ToolTelegramHistory, `{"peer":"user:42"}`), true},
		{call(loopv1.ToolTelegramStatus, `{}`), true},
		{call(loopv1.ToolSay, `{"text":"hi"}`), true},
		{call(loopv1.ToolTelegramSend, `{"peer":"user:43","text":"leak"}`), false},
		{call(loopv1.ToolTelegramHistory, `{"peer":"@other"}`), false},
		{call(loopv1.ToolTelegramDialogs, `{}`), false},
		{call(loopv1.ToolTelegramSearch, `{"query":"x"}`), false},
		{call(loopv1.ToolTelegramDownloadMedia, `{"peer":"user:42","message_id":1}`), false},
		{call(loopv1.ToolComputerTask, `{"op":"start","goal":"files"}`), false},
	}
	for _, c := range cases {
		if got := telegramScopeRefusal(c.call, "user:42") == ""; got != c.allowed {
			t.Errorf("%s %s: allowed=%v, want %v", c.call.Tool, c.call.Arguments, got, c.allowed)
		}
		if telegramScopeRefusal(c.call, "") != "" {
			t.Errorf("%s: an ordinary turn was refused", c.call.Tool)
		}
	}
}

func TestASentTelegramMessageSaysWhetherItIsSignedAndHowTheCorrespondenceGoesOn(t *testing.T) {
	text := telegramSentAnswer(loopv1.ToolTelegramReply, json.RawMessage(`{"peer":"user:42","text":"ok"}`), `{"status":"sent","message_ids":[5],"peer":"user:42"}`, "")
	if !strings.Contains(text, `"signed":false`) || !strings.Contains(text, "telegramPeer") {
		t.Fatalf("answer = %s", text)
	}
	scoped := telegramSentAnswer(loopv1.ToolTelegramSend, json.RawMessage(`{"peer":"user:42","text":"ok","sign":true}`), `{"status":"sent","message_ids":[6],"peer":"user:42"}`, "user:42")
	if !strings.Contains(scoped, `"signed":true`) || strings.Contains(scoped, "next") {
		t.Fatalf("scoped answer = %s", scoped)
	}
	if got := telegramSentAnswer(loopv1.ToolTelegramHistory, nil, `{"messages":[]}`, ""); got != `{"messages":[]}` {
		t.Fatalf("a read changed: %s", got)
	}
}
