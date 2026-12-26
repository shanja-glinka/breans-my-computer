package codexcli

import (
	"encoding/json"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// observeHelperEvent reads the provider's item envelope, never a tool name from a result or the answer.
func observeHelperEvent(reads ports.HelperReads, ev event, raw []byte) {
	switch ev.Type {
	case "thread.started", "turn.started", "turn.completed":
		return
	case "item.started", "item.updated", "item.completed":
	default:
		reads.Foreign()
		return
	}
	if ev.Item == nil {
		reads.Foreign()
		return
	}
	switch ev.Item.Type {
	case "agent_message", "reasoning", "todo_list":
		return
	case "command_execution", "file_change", "mcp_tool_call":
	default:
		reads.Foreign()
		return
	}
	var data struct {
		Item struct {
			Command, Server, Tool string
			Arguments             json.RawMessage
			Changes               []struct{ Path string }
		}
	}
	if json.Unmarshal(raw, &data) != nil {
		reads.Foreign()
		return
	}
	item := data.Item
	switch ev.Item.Type {
	case "command_execution":
		reads.Command(item.Command)
	case "file_change":
		if len(item.Changes) == 0 {
			reads.Foreign()
		}
		for _, change := range item.Changes {
			reads.File(change.Path)
		}
	case "mcp_tool_call":
		if item.Server != "breans_computer" {
			reads.Foreign()
			return
		}
		switch item.Tool {
		case "computer_help":
		case "page_look":
			// The MCP handler records the URL itself even if the CLI omits the arguments.
			var in struct{ URL, File string }
			if len(item.Arguments) > 0 && (json.Unmarshal(item.Arguments, &in) != nil || in.URL != "" || in.File == "") {
				reads.Foreign()
			}
		default:
			reads.Foreign()
		}
	}
}
