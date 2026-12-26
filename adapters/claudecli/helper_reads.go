package claudecli

import (
	"encoding/json"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// observeHelperLine classifies native calls locally. The server sees neither their arguments nor their results.
func observeHelperLine(reads ports.HelperReads, l line) {
	switch l.Type {
	case "system", "rate_limit_event", "result", "user":
		return
	case "assistant":
	default:
		reads.Foreign()
		return
	}
	var blocks []struct {
		Type, Name string
		Input      json.RawMessage
	}
	if l.Message == nil || json.Unmarshal(l.Message.Content, &blocks) != nil || blocks == nil {
		reads.Foreign()
		return
	}
	for _, block := range blocks {
		switch block.Type {
		case "thinking", "redacted_thinking", "text":
			continue
		case "tool_use":
		default:
			reads.Foreign()
			return
		}
		var in struct {
			FilePath                          string `json:"file_path"`
			Path, Command, File, URL, Pattern string
		}
		if json.Unmarshal(block.Input, &in) != nil {
			reads.Foreign()
			return
		}
		switch block.Name {
		case "StructuredOutput", "mcp__breans_computer__computer_help":
		case "mcp__breans_computer__page_look":
			if in.URL != "" || in.File == "" {
				reads.Foreign()
			}
		case "Write", "Edit", "Read":
			reads.File(in.FilePath)
		case "Glob", "Grep":
			if in.Path != "" {
				reads.File(in.Path)
			} else {
				reads.File(".")
			}
			if block.Name == "Glob" {
				reads.File(in.Pattern)
			}
		case "Bash":
			reads.Command(in.Command)
		default:
			reads.Foreign()
		}
	}
}
