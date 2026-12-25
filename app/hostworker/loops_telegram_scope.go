package hostworker

import (
	"encoding/json"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// telegramScopedTool reports the Telegram tools of a run of a Telegram dialog (D-194 item 2): its chat only, read and answered.
func telegramScopedTool(tool string) bool {
	switch tool {
	case loopv1.ToolTelegramStatus, loopv1.ToolTelegramHistory, loopv1.ToolTelegramSend, loopv1.ToolTelegramReply,
		loopv1.ToolTelegramReact, loopv1.ToolTelegramMarkRead, loopv1.ToolTelegramEdit:
		return true
	}
	return false
}

// telegramScopeRefusal is the answer to a call a turn that began with a run of a Telegram dialog may not make, "" when it may. The words of
// such a turn came from another person, so it reads and writes only its chat and never starts the computer; Messenger refuses a write to
// another chat on its own as well.
func telegramScopeRefusal(call ports.ToolCall, scope string) string {
	if scope == "" {
		return ""
	}
	if call.Tool == loopv1.ToolComputerTask {
		return "The computer is closed in a run of a Telegram correspondence: its messages come from another person. Ask the owner in the chat if the correspondence needs it."
	}
	if !loopv1.IsTelegramTool(call.Tool) {
		return ""
	}
	if !telegramScopedTool(call.Tool) {
		return "In a run of a Telegram correspondence only its chat " + scope + " is open: read it with telegram_history and answer there."
	}
	var args struct {
		Peer string `json:"peer"`
	}
	if call.Tool != loopv1.ToolTelegramStatus && (json.Unmarshal(call.Arguments, &args) != nil || args.Peer != scope) {
		return "In a run of a Telegram correspondence only its chat is open: name it as peer " + scope + "."
	}
	return ""
}

// telegramSendTool reports the writes that put a message into a chat.
func telegramSendTool(tool string) bool {
	switch tool {
	case loopv1.ToolTelegramSend, loopv1.ToolTelegramReply, loopv1.ToolTelegramSendMedia, loopv1.ToolTelegramForward, loopv1.ToolTelegramEdit:
		return true
	}
	return false
}

// telegramSentAnswer adds to the answer of a sent message whether it carries the signature, so the agent never guesses it from an older
// message, and, outside a run of a dialog, how the correspondence goes on without anyone reminding the agent (D-194 item 2–3).
func telegramSentAnswer(tool string, args json.RawMessage, text, scope string) string {
	if !telegramSendTool(tool) {
		return text
	}
	var answer map[string]any
	if json.Unmarshal([]byte(text), &answer) != nil || answer["status"] != "sent" && answer["status"] != "already_sent" {
		return text
	}
	var in struct {
		Sign bool `json:"sign"`
	}
	_ = json.Unmarshal(args, &in)
	answer["signed"] = in.Sign
	if scope == "" {
		answer["next"] = "If the owner asked you to carry on this correspondence or to wait for an answer, keep it as an assignment with telegramPeer set to this peer now: the computer wakes you on each answer, also after it was off. A single message the owner asked for needs none."
	}
	out, err := json.Marshal(answer)
	if err != nil {
		return text
	}
	return string(out)
}
