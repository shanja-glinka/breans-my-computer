package workparticipantmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestReadOfAnImageFileReturnsTheStandardMCPImageBlock: the answer of the host to read_attachment may carry an image; the tool returns it
// next to the text as a content block of type image (base64 on the wire) with the type from the content, and the bytes are not in the text.
func TestReadOfAnImageFileReturnsTheStandardMCPImageBlock(t *testing.T) {
	t.Parallel()
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 64)...)
	session, _ := connect(t, func(_ context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		if call.RequestID == "refused-with-image" {
			return ports.WorkParticipantResponse{RequestID: call.RequestID, Status: "refused", Effect: "none", Code: "x", Image: &ports.WorkParticipantImage{MIME: "image/png", Data: png}}, nil
		}
		return ports.WorkParticipantResponse{RequestID: call.RequestID, Status: "applied", Effect: "none", Data: json.RawMessage(`{"note":"an image"}`), Image: &ports.WorkParticipantImage{MIME: "image/png", Data: png}}, nil
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "work_read", Arguments: map[string]any{"request_id": "img", "operation": "read_attachment", "source_id": "f"}})
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("the result: %+v, %v", result, err)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || bytes.Contains([]byte(text.Text), []byte("PNG")) {
		t.Fatalf("the text block: %+v", result.Content[0])
	}
	image, ok := result.Content[1].(*mcp.ImageContent)
	if !ok || image.MIMEType != "image/png" || !bytes.Equal(image.Data, png) {
		t.Fatalf("the image block: %+v", result.Content[1])
	}
	// A refusal carries no image.
	refused, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "work_read", Arguments: map[string]any{"request_id": "refused-with-image", "operation": "read_attachment", "source_id": "f"}})
	if err != nil || !refused.IsError || len(refused.Content) != 1 {
		t.Fatalf("a refusal with an image: %+v, %v", refused, err)
	}
}
