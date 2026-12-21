package claudecli

import (
	"bytes"
	"encoding/json"
	"strings"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// imageBlockOverhead is what one image block adds to its data in a line, at most: the shortest one,
// {"type":"image","source":{"type":"base64","data":""}}, is longer.
const imageBlockOverhead = 32

// imageEcho is the number of bytes of one line of the stream-json output that are the image echo of a tool call, 0 for any other line. Only a
// user line counts, and of it only the data of the image parts inside the content of its tool_result blocks whose source is base64 of an image/*
// media type and whose data is an image (it decodes to a PNG, JPEG, GIF or WebP signature, [orch.ImagePayloadBytes]), plus a small fixed envelope
// per block: the text a tool returned, other blocks of the message (an image the line holds outside a tool result included), a part whose data is
// no image and anything else on the line stay charged as text.
func imageEcho(line []byte) int {
	if !bytes.Contains(line, []byte(`"image"`)) || !bytes.Contains(line, []byte("tool_result")) {
		return 0
	}
	var ev struct {
		Type    string `json:"type"`
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "user" || ev.Message == nil {
		return 0
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(ev.Message.Content, &blocks) != nil {
		return 0
	}
	n := 0
	for _, block := range blocks {
		if block.Type != "tool_result" {
			continue
		}
		var parts []struct {
			Type   string `json:"type"`
			Source *struct {
				Type      string `json:"type"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"source"`
		}
		if json.Unmarshal(block.Content, &parts) != nil {
			continue
		}
		for _, part := range parts {
			if part.Type != "image" || part.Source == nil || part.Source.Type != "base64" || !strings.HasPrefix(part.Source.MediaType, "image/") {
				continue
			}
			if data := orch.ImagePayloadBytes(part.Source.Data); data > 0 {
				n += data + imageBlockOverhead
			}
		}
	}
	return n
}
