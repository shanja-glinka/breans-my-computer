package codexcli

import (
	"bytes"
	"encoding/json"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// imageBlockOverhead is what one MCP image block adds to its data in a line, at most: {"type":"image","data":"","mimeType":"image/png"} is longer.
const imageBlockOverhead = 32

// imageEcho is the number of bytes of one line of `codex exec --json` that are the image echo of a tool call, 0 for any other line. Only the
// item.completed event of an MCP tool call counts, and of it only the data of its image blocks that is an image (base64 that decodes to a PNG,
// JPEG, GIF or WebP signature, [orch.ImagePayloadBytes]), plus a small fixed envelope per block: the text the tool returned, the rest of the item,
// any other event and anything else on the line stay charged as text, and so does an image block whose data is no image (pinned source:
// codex-rs/exec/src/exec_events.rs, McpToolCallItemResult.content; item.started has no result).
func imageEcho(line []byte) int {
	if !bytes.Contains(line, []byte(`"image"`)) || !bytes.Contains(line, []byte("mcp_tool_call")) {
		return 0
	}
	var ev struct {
		Type string `json:"type"`
		Item *struct {
			Type   string `json:"type"`
			Result *struct {
				Content []struct {
					Type string `json:"type"`
					Data string `json:"data"`
				} `json:"content"`
			} `json:"result"`
		} `json:"item"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "item.completed" || ev.Item == nil || ev.Item.Type != "mcp_tool_call" || ev.Item.Result == nil {
		return 0
	}
	n := 0
	for _, block := range ev.Item.Result.Content {
		if block.Type != "image" {
			continue
		}
		if data := orch.ImagePayloadBytes(block.Data); data > 0 {
			n += data + imageBlockOverhead
		}
	}
	return n
}
