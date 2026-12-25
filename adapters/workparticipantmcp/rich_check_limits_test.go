package workparticipantmcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agentsheet"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
)

func post(t *testing.T, server ports.WorkParticipantToolSession, tool string, arguments map[string]any) (status int, text string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	if err != nil {
		t.Fatal(err)
	}
	return postRaw(t, server, string(body))
}

func postRaw(t *testing.T, server ports.WorkParticipantToolSession, body string) (status int, text string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.Address(), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+server.Token())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	reply, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(reply)
}

func startForLimits(t *testing.T) ports.WorkParticipantToolSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	server, err := (Factory{}).Start(ctx, func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{Status: "pending", Effect: "none"}, nil
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = server.Close() })
	return server
}

// F17 of the review of IMPL-078: a call of rich_check may carry the longest message and a whole window (more than the 68 KiB of a skill call), and no
// other request may.
func TestRichCheckHasItsOwnBoundOnTheCatalogueOfTheSkills(t *testing.T) {
	t.Parallel()
	server := startForLimits(t)
	big := strings.Repeat("я", 40000) // 80 KB
	if status, reply := post(t, server, "rich_check", map[string]any{"markdown": big, "sheet": map[string]any{"title": "T"}}); status != http.StatusOK || strings.Contains(reply, "invalid request") {
		t.Fatalf("a call of rich_check of %d bytes: %d %s", len(big), status, reply)
	}
	if status, _ := post(t, server, workskillv1.OperationWorkList, map[string]any{"request_id": "r1", "kind": "items", "padding": strings.Repeat("x", maxHTTPRequestBytes)}); status != http.StatusBadRequest {
		t.Fatalf("a skill call over the bound of the skills: %d", status)
	}
	if status, _ := post(t, server, "rich_check", map[string]any{"markdown": strings.Repeat("x", richcheckmcp.MaxRequestBytes)}); status != http.StatusBadRequest {
		t.Fatalf("a call over the bound of the check: %d", status)
	}
	if status, _ := postRaw(t, server, "["+strings.Repeat(" ", maxHTTPRequestBytes)+"]"); status != http.StatusBadRequest {
		t.Fatalf("a request of another shape over the bound of the skills: %d", status)
	}
}

// F11 of the review of IMPL-078: the window of work_prepare is measured as the agent sent it. The arguments are encoded again on their way to the
// work core, which drops the spaces between tokens; a window of more than 16 KiB with its spaces is refused here, with the limit of its source,
// and the same window without them is taken.
func TestAWindowIsMeasuredAsTheAgentSentItBeforeTheArgumentsAreEncodedAgain(t *testing.T) {
	t.Parallel()
	server := startForLimits(t)
	compact := `{"title":"T","blocks":[{"kind":"question","id":"q","header":"Q","text":"?","type":"text"}]}`
	spaced := `{"title":"T","blocks":[{"kind":"question","id":"q","header":"Q","text":"?","type":"text"}]` + strings.Repeat(" ", agentsheet.MaxSpecBytes) + `}`
	call := func(window string) string {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"work_prepare","arguments":{"request_id":"r1","action":{"action":"ask","question":"?","sheet":` + window + `}}}}`
		status, reply := postRaw(t, server, body)
		if status != http.StatusOK {
			t.Fatalf("status %d: %s", status, reply)
		}
		return reply
	}
	if reply := call(spaced); !strings.Contains(reply, "too_large") || !strings.Contains(reply, "invalid_arguments") {
		t.Fatalf("a window over the limit of its source with its spaces: %s", reply)
	}
	if reply := call(compact); strings.Contains(reply, "too_large") {
		t.Fatalf("a small window was refused: %s", reply)
	}
}
