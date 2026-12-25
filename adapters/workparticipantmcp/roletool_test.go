package workparticipantmcp

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func connectWithRoleTools(t *testing.T, roleTool func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error)) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	call := func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{}, errors.New("not used")
	}
	server, err := (Factory{}).StartWithRoleTools(ctx, call, roleTool)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = server.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "work-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// TestWorkRoleImageOutputReachesTheAgentAsTypedMCPContent: the role-tool image bytes remain outside the JSON result and arrive as one
// standard MCP image block beside the metadata text.
func TestWorkRoleImageOutputReachesTheAgentAsTypedMCPContent(t *testing.T) {
	t.Parallel()
	marker := []byte("synthetic-work-image-marker")
	imageBytes := append(bytes.Clone(marker), bytes.Repeat([]byte{0x5a}, 300<<10)...)
	session := connectWithRoleTools(t, func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{
			Status: string(workskillv1.StatusApplied), Effect: string(workskillv1.EffectNone),
			Data:  workskillv1.ToolOutcome{ExitCode: 0}.Encode(),
			Image: &ports.WorkParticipantImage{MIME: "image/png", Data: imageBytes},
		}, nil
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: workskillv1.OperationTool, Arguments: map[string]any{"name": "capture_screen"}})
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("the result: %+v, %v", result, err)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || bytes.Contains([]byte(text.Text), marker) {
		t.Fatalf("the metadata text contains image bytes: %+v", result.Content[0])
	}
	image, ok := result.Content[1].(*mcp.ImageContent)
	if !ok || image.MIMEType != "image/png" || !bytes.Equal(image.Data, imageBytes) {
		t.Fatalf("the typed image block: %+v", result.Content[1])
	}
}

// TestTheCatalogOfVersionTwoAddsWorkToolAndVersionOneDoesNot (IMPL-070 B5a, D-129): the server of version 2 offers exactly the names
// of SkillNamesV2, the server of version 1 exactly those of V1, and a call of work_tool reaches the host callback with the name and
// the values only: a field the schema does not declare, a value that is not text and a name that is too long never reach it.
func TestTheCatalogOfVersionTwoAddsWorkToolAndVersionOneDoesNot(t *testing.T) {
	t.Parallel()
	var got ports.WorkRoleToolCall
	var calls int
	session := connectWithRoleTools(t, func(_ context.Context, call ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		calls++
		got = call
		return ports.WorkParticipantResponse{Status: "applied", Effect: "none", Data: workskillv1.ToolOutcome{Output: "hi\n"}.Encode()}, nil
	})
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	want := append(workskillv1.SkillNamesV2(), "rich_check")
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("tools %v, want %v", names, want)
	}
	v1, _ := connect(t, func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{}, nil
	})
	listedV1, err := v1.ListTools(t.Context(), nil)
	if err != nil || slices.ContainsFunc(listedV1.Tools, func(tool *mcp.Tool) bool { return tool.Name == workskillv1.OperationTool }) {
		t.Fatalf("the catalog of version 1 offers work_tool: %v %v", listedV1, err)
	}

	result, response := callTool(t, session, "work_tool", map[string]any{"name": "echo_text", "arguments": map[string]any{"text": "hi"}})
	if result.IsError || response.Status != "applied" || calls != 1 || got.Name != "echo_text" || got.Arguments["text"] != "hi" {
		t.Fatalf("call: %+v %+v, calls %d, got %+v", result, response, calls, got)
	}
	for _, bad := range []map[string]any{
		{"name": "echo_text", "role": "x"},
		{"name": "echo_text", "arguments": map[string]any{"text": 5}},
		{"arguments": map[string]any{"text": "hi"}},
		{"name": "echo_text", "work_id": "w"},
	} {
		result, response := callTool(t, session, "work_tool", bad)
		if !result.IsError || response.Code != "invalid_arguments" {
			t.Fatalf("arguments %v were accepted: %+v %+v", bad, result, response)
		}
	}
	if calls != 1 {
		t.Fatalf("a refused call reached the host: %d", calls)
	}
}

// TestAFailedWorkToolTransportSaysTheOutcomeIsUnknown: when the computer's answer is lost the program may have run, and the agent
// is told so instead of being invited to repeat it.
func TestAFailedWorkToolTransportSaysTheOutcomeIsUnknown(t *testing.T) {
	t.Parallel()
	session := connectWithRoleTools(t, func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{}, errors.New("socket closed")
	})
	result, response := callTool(t, session, "work_tool", map[string]any{"name": "echo_text"})
	if !result.IsError || response.Status != string(workskillv1.StatusUnknown) || response.Code != "tool_transport_unknown" {
		t.Fatalf("%+v %+v", result, response)
	}
}

// TestWorkImageBudgetExhaustionDoesNotInventReceiptRecovery checks two individually legal images crossing the attempt budget.
func TestWorkImageBudgetExhaustionDoesNotInventReceiptRecovery(t *testing.T) {
	t.Parallel()
	calls := 0
	session := connectWithRoleTools(t, func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		calls++
		return ports.WorkParticipantResponse{Status: "applied", Effect: "none", Image: &ports.WorkParticipantImage{MIME: "image/png", Data: bytes.Repeat([]byte{0x5a}, 5<<20)}}, nil
	})
	first, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: workskillv1.OperationTool, Arguments: map[string]any{"name": "capture_screen"}})
	if err != nil || first.IsError || len(first.Content) != 2 {
		t.Fatalf("first image: %+v, %v", first, err)
	}
	second, response := callTool(t, session, workskillv1.OperationTool, map[string]any{"name": "capture_screen"})
	if calls != 2 || !second.IsError || response.Status != "unknown" || response.Effect != "unknown" || response.Code != "participant_response_too_large" || len(second.Content) != 1 {
		t.Fatalf("second image: %+v %+v, calls %d", second, response, calls)
	}
	recovery := strings.Join(response.Recovery, " ")
	if response.RequestID != "" || strings.Contains(recovery, "work_receipt") || !strings.Contains(recovery, "checked its effect another way") {
		t.Fatalf("impossible recovery: %+v", response)
	}
}
