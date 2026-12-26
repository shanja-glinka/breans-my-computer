package workparticipantmcp

import (
	"context"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestServiceUsesWorkToolWithTextArguments(t *testing.T) {
	const selection = `{"item":"tea"}`
	calls := make(chan ports.WorkRoleToolCall, 2)
	session := connectWithRoleTools(t, func(_ context.Context, call ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		calls <- call
		return ports.WorkParticipantResponse{Status: "applied", Effect: "none"}, nil
	})
	args := map[string]any{"op": "read", "service": "Inventory", "tool": "find", "arguments": selection}
	input := map[string]any{"name": "service", "arguments": args}
	if result, _ := callTool(t, session, "work_tool", input); result.IsError || len(calls) != 1 {
		t.Fatal("work_tool did not forward a read")
	}
	if call := <-calls; call.Name != "service" || call.Arguments["arguments"] != selection {
		t.Fatalf("selection changed: %+v", call)
	}
	args["arguments"] = map[string]string{"item": "tea"}
	if result, _ := callTool(t, session, "work_tool", input); !result.IsError || len(calls) != 0 {
		t.Fatal("the service bypassed the text-only Work argument schema")
	}
}
