package productmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// TestComputerHelpOnlyTheLeadCanOfferCards checks that only a task handoff can give the lead a wait condition.
func TestComputerHelpOnlyTheLeadCanOfferCards(t *testing.T) {
	for name, lead := range map[string]bool{"lead": true, "executor": false} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			server, err := (Factory{}).StartComputerHelp(t.Context(), lead, nil, func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
				calls++
				return personalv1.HelpRaiseResponse{Outcome: personalv1.HelpTaskOffered, RequestID: "h-1"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close() //nolint:errcheck // test-owned server
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			client := mcp.NewClient(&mcp.Implementation{Name: "computer-help-test", Version: "1"}, nil)
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{token: server.Token()}}, DisableStandaloneSSE: true}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close() //nolint:errcheck // test-owned client
			listed, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(listed.Tools[0])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"task"`) != lead {
				t.Fatalf("tool: %s", raw)
			}
			// Codex treats missing hints as destructive and open-world and refuses the
			// proposal in an unattended work turn before the owner can see the card.
			hints := listed.Tools[0].Annotations
			if hints == nil || hints.ReadOnlyHint || hints.IdempotentHint || hints.DestructiveHint == nil || *hints.DestructiveHint || hints.OpenWorldHint == nil || *hints.OpenWorldHint {
				t.Fatalf("unexpected computer_help annotations: %s", raw)
			}
			for _, need := range []string{personalv1.NeedRole, personalv1.NeedSkill} {
				if strings.Contains(string(raw), `"`+need+`"`) != lead {
					t.Fatalf("unexpected %s access: %s", need, raw)
				}
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "computer_help", Arguments: map[string]any{
					"need": need, "diagnosis": "We cannot verify a price.", "instruction": "Compare the quote with the invoice.",
				}})
				if !lead {
					if (err == nil && !result.IsError) || calls != 0 {
						t.Fatalf("a non-lead proposed %s", need)
					}
					continue
				}
				if err != nil || result.IsError {
					t.Fatalf("proposal %s: %v, %v", need, result, err)
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, "owner will decide") || strings.Contains(text, "computer:") || strings.Contains(text, "wait") {
					t.Fatalf("the proposal blocked Work: %s", text)
				}
			}
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "computer_help", Arguments: map[string]any{"need": "task", "diagnosis": "Тесты", "instruction": "Запусти тесты"}})
			if !lead {
				if (err == nil && !result.IsError) || calls != 0 {
					t.Fatalf("an executor offered a request: %+v, %v", result, err)
				}
				return
			}
			if err != nil || result.IsError || calls != 3 {
				t.Fatalf("offer: %+v, %v", result, err)
			}
			if text := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "computer:h-1") || !strings.Contains(text, "ещё не передано") {
				t.Fatalf("answer: %s", text)
			}
		})
	}
}
