package productmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

func TestComputerHelpServerExposesOnlyTheThreeModelFields(t *testing.T) {
	ctx := t.Context()
	calls := 0
	server, err := (Factory{}).StartComputerHelp(ctx, false, nil, func(context.Context, personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
		calls++
		return personalv1.HelpRaiseResponse{Outcome: "created"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close() //nolint:errcheck // test-owned server
	requestCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	client := mcp.NewClient(&mcp.Implementation{Name: "computer-help-test", Version: "1"}, nil)
	session, err := client.Connect(requestCtx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{token: server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close() //nolint:errcheck // test-owned client
	listed, err := session.ListTools(requestCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "computer_help" {
		t.Fatalf("catalog=%+v", listed.Tools)
	}
	raw, err := json.Marshal(listed.Tools[0].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		AdditionalProperties bool                       `json:"additionalProperties"`
		Properties           map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.AdditionalProperties || len(schema.Properties) != 3 || schema.Properties["need"] == nil || schema.Properties["diagnosis"] == nil || schema.Properties["instruction"] == nil {
		t.Fatalf("identity is model-visible: %s", raw)
	}
	result, err := session.CallTool(requestCtx, &mcp.CallToolParams{Name: "computer_help", Arguments: map[string]any{"need": "other", "diagnosis": "blocked", "instruction": "explain", "ownerId": "victim"}})
	if err == nil && !result.IsError {
		t.Fatal("forged identity field accepted")
	}
	if calls != 0 {
		t.Fatal("forged model input reached the authenticated caller")
	}
}
