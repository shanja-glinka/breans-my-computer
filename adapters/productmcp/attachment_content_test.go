package productmcp

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

func TestVideoAttachmentFramesAreDeliveredAsAnMCPImage(t *testing.T) {
	frame := []byte{0xff, 0xd8, 0xff, 0xd9}
	server, err := (Factory{}).Start(t.Context(), func(_ context.Context, call producttools.Call) (producttools.Result, error) {
		if call.Operation != "read_attachment" || call.MediaID != "video" {
			t.Errorf("unexpected selected source: %+v", call)
		}
		return producttools.Result{
			File:           &contextstate.File{ID: "video", Kind: string(media.KindDocument), MIME: media.MIMEMP4},
			Representation: "content", Status: "partial", MIME: media.MIMEJPEG, Reason: "sampled frames", Data: frame,
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "attachment-fixture", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{token: server.Token()}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	out, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "read_attachment", Arguments: map[string]any{"messageId": "message", "revision": 1, "mediaId": "video"},
	})
	if err != nil || out.IsError || len(out.Content) != 2 {
		t.Fatalf("read attachment returned %+v: %v", out, err)
	}
	img, ok := out.Content[1].(*mcp.ImageContent)
	if !ok || img.MIMEType != media.MIMEJPEG || !bytes.Equal(img.Data, frame) {
		t.Fatalf("sampled video lost the image content block: %+v", out.Content[1])
	}
}
