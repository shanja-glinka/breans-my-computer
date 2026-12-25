package productmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
)

func callBody(t *testing.T, tool string, arguments map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// F17 of the review of IMPL-078: the larger bound of the transport is the bound of a call of rich_check alone. The product listeners keep their
// ordinary 32 KiB for every other request, and take a message of the longest reply (and a window) in the check.
func TestOnlyACallOfRichCheckMayBeLargerThanAnOrdinaryRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	chat, err := (Factory{}).Start(ctx, noRead)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chat.Close() })
	main, err := (Factory{}).StartWork(ctx, "", "", noRead)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = main.Close() })
	for name, session := range map[string]ports.ToolSession{"chat": chat, "main session": main} {
		big := strings.Repeat("я", 40000) // 80 KB of text: over the ordinary bound, far inside that of the check
		if status, reply := rawPost(t, session.Address(), session.Token(), callBody(t, producttools.OpRichCheck, map[string]any{"markdown": big})); status != http.StatusOK {
			t.Errorf("%s: a call of rich_check of %d bytes: %d %s", name, len(big), status, reply)
		}
		padded := map[string]any{"cursor": 0, "padding": strings.Repeat("x", ordinaryRequestBytes)}
		if status, _ := rawPost(t, session.Address(), session.Token(), callBody(t, "list_resources", padded)); status != http.StatusBadRequest {
			t.Errorf("%s: a read of %d bytes was let on: %d", name, ordinaryRequestBytes, status)
		}
		// A request of any other method or shape is as small as before, a batch included.
		batch := "[" + callBody(t, producttools.OpRichCheck, map[string]any{"markdown": big}) + "]"
		if status, _ := rawPost(t, session.Address(), session.Token(), batch); status != http.StatusBadRequest {
			t.Errorf("%s: a batch of %d bytes was let on: %d", name, len(batch), status)
		}
		over := callBody(t, producttools.OpRichCheck, map[string]any{"markdown": strings.Repeat("x", richcheckmcp.MaxRequestBytes)})
		if status, _ := rawPost(t, session.Address(), session.Token(), over); status != http.StatusBadRequest {
			t.Errorf("%s: a call over the bound of the check was let on: %d", name, status)
		}
		// A small read is as before.
		if status, reply := rawPost(t, session.Address(), session.Token(), callBody(t, "list_resources", map[string]any{"cursor": 0})); status != http.StatusOK {
			t.Errorf("%s: a small read: %d %s", name, status, reply)
		}
	}
}
