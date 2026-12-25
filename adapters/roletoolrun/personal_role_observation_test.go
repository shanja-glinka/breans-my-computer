package roletoolrun_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workparticipantmcp"
)

type roleObservationBearer string

func (b roleObservationBearer) RoundTrip(req *http.Request) (*http.Response, error) {
	request := req.Clone(req.Context())
	request.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(request)
}

func TestPersonalRoleMCPDispatchesFrozenDesktopObservation(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	tool := orchv1.PersonalRoleTool{Name: "observe", Command: "agent-desktop snapshot", Purpose: "Observe the desktop.", WhenToUse: "Read the current window."}
	executor := roletoolrun.Executor{}
	server, err := (workparticipantmcp.Factory{}).StartPersonalRole(t.Context(), []orchv1.PersonalRoleTool{tool}, func(ctx context.Context, call ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		ctx = personalupdate.WithDesktopRoleScope(ctx, personalupdate.DesktopRoleScope{ObserveOnly: true})
		run, err := executor.RunPersonalRole(ctx, dir, tool, call.Arguments)
		return ports.PersonalRoleToolResult{Allowed: err == nil, Output: run.Output, ExitCode: run.ExitCode}, err
	})
	if errors.Is(err, os.ErrPermission) {
		t.Skipf("loopback MCP listener unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	transport := &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: roleObservationBearer(server.Token())}, DisableStandaloneSSE: true}
	client := mcp.NewClient(&mcp.Implementation{Name: "observation-test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name})
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("the frozen observation did not reach the runner: %+v, %v", result, err)
	}
	var outcome ports.PersonalRoleToolResult
	reply, ok := result.Content[0].(*mcp.TextContent)
	if !ok || json.Unmarshal([]byte(reply.Text), &outcome) != nil || !outcome.Allowed || outcome.ExitCode != 1 ||
		outcome.Output != `{"ok":false,"error":"desktop_unavailable_or_unverified"}` {
		t.Fatalf("unsigned test environment did not receive a bounded refusal: %+v", result.Content)
	}
}
