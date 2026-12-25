package workparticipantmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func connectPersonalRole(t *testing.T, tools []orchv1.PersonalRoleTool, call func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error)) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	server, err := (Factory{}).StartPersonalRole(ctx, tools, call)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = server.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "personal-role-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestPersonalRoleMCPExposesOnlyFrozenToolsAndStrictArguments(t *testing.T) {
	t.Parallel()
	tools := []orchv1.PersonalRoleTool{{Name: "echo_text", Purpose: "Print supplied text.", WhenToUse: "When the owner asks.", Command: "printf {text}", Arguments: []orchv1.PersonalRoleToolArgument{{Name: "text", Description: "Text to print.", Required: true}}}}
	var calls int
	var received ports.PersonalRoleToolCall
	session := connectPersonalRole(t, tools, func(_ context.Context, call ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		calls++
		received = call
		return ports.PersonalRoleToolResult{Allowed: true, Output: "hello"}, nil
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
	if len(names) != 1 || names[0] != "echo_text" || slices.Contains(names, workskillv1.OperationRead) || slices.Contains(names, workskillv1.OperationSend) {
		t.Fatalf("personal MCP exposed tools %v", names)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo_text", Arguments: map[string]any{"text": "hello"}})
	if err != nil || result.IsError || calls != 1 || received.ToolName != "echo_text" || received.Arguments["text"] != "hello" {
		t.Fatalf("call = %+v, %v; calls=%d received=%+v", result, err, calls, received)
	}
	if len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != `{"allowed":true,"output":"hello","exitCode":0}` {
		t.Fatalf("legacy text result bytes changed: %+v", result.Content)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo_text"})
	if err != nil || !result.IsError || calls != 1 {
		t.Fatalf("missing required argument reached callback: %+v, %v; calls=%d", result, err, calls)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo_text", Arguments: map[string]any{"text": 42}})
	if err != nil || !result.IsError || calls != 1 {
		t.Fatalf("non-text argument reached callback: %+v, %v; calls=%d", result, err, calls)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo_text", Arguments: map[string]any{"text": "hello", "work_id": "forged"}})
	if err != nil || !result.IsError || calls != 1 {
		t.Fatalf("undeclared arguments reached callback: %+v, %v; calls=%d", result, err, calls)
	}
}

// codexNeedsApproval mirrors requires_mcp_tool_approval of Codex CLI (codex-rs/core/src/mcp_tool_call.rs at
// 979011409de0a60b52f179721948e65531d26144) over the serialized hints: destructiveHint true needs approval,
// readOnlyHint true runs, otherwise a missing destructiveHint or openWorldHint needs approval, which the
// global "never" policy refuses.
func codexNeedsApproval(hints map[string]any) bool {
	destructive, hasDestructive := hints["destructiveHint"].(bool)
	if hasDestructive && destructive {
		return true
	}
	if readOnly, _ := hints["readOnlyHint"].(bool); readOnly {
		return false
	}
	openWorld, hasOpenWorld := hints["openWorldHint"].(bool)
	return !hasDestructive || !hasOpenWorld || openWorld
}

func TestPersonalRoleMCPAnnotationsLetCodexAutoApprovalRunStateChangingTools(t *testing.T) {
	t.Parallel()
	tools := []orchv1.PersonalRoleTool{
		{Name: "desktop_call", Purpose: "Act on the desktop.", WhenToUse: "When the owner asks.", Command: "act", ChangesState: true},
		{Name: "desktop_image", Purpose: "Look at the desktop.", WhenToUse: "When the owner asks.", Command: "look"},
	}
	session := connectPersonalRole(t, tools, func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		return ports.PersonalRoleToolResult{Allowed: true}, nil
	})
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 2 {
		t.Fatalf("listed %d tools", len(listed.Tools))
	}
	for _, tool := range listed.Tools {
		changes := tool.Name == "desktop_call"
		encoded, err := json.Marshal(tool.Annotations)
		if err != nil {
			t.Fatal(err)
		}
		var hints map[string]any
		if err := json.Unmarshal(encoded, &hints); err != nil {
			t.Fatal(err)
		}
		if hints["destructiveHint"] != false || hints["openWorldHint"] != false {
			t.Fatalf("%s: destructiveHint and openWorldHint must serialize explicitly false: %s", tool.Name, encoded)
		}
		if got, _ := hints["readOnlyHint"].(bool); got == changes {
			t.Fatalf("%s: readOnlyHint must stay truthful (changesState=%v): %s", tool.Name, changes, encoded)
		}
		if codexNeedsApproval(hints) {
			t.Fatalf("%s: Codex auto approval would require approval: %s", tool.Name, encoded)
		}
	}
}

func TestPersonalRoleMCPReturnsOnlyTypedImageContentForVersionedTool(t *testing.T) {
	t.Parallel()
	pngBytes := syntheticPNG(t)
	session := connectPersonalRole(t, []orchv1.PersonalRoleTool{{
		Name: "observe", Purpose: "Capture a view.", WhenToUse: "When visual context is needed.", Command: "capture",
		ImageOutputVersion: orchv1.PersonalRoleImageOutputVersionPNGBase64V1,
	}}, func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		return ports.PersonalRoleToolResult{
			Allowed: true, ExitCode: 0, Output: base64.StdEncoding.EncodeToString(pngBytes),
			ImageMIMEType: "image/png", ImageData: pngBytes,
		}, nil
	})

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "observe"})
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("image result = %+v, %v", result, err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, base64.StdEncoding.EncodeToString(pngBytes)) || strings.Contains(text, "image/png") {
		t.Fatalf("PNG envelope leaked into text content: %s", text)
	}
	imageContent, ok := result.Content[1].(*mcp.ImageContent)
	if !ok || imageContent.MIMEType != "image/png" || !bytes.Equal(imageContent.Data, pngBytes) {
		t.Fatalf("MCP image content = %+v", result.Content[1])
	}
}

func TestPersonalRoleMCPSuppressesInvalidOrFailedImageResults(t *testing.T) {
	t.Parallel()
	pngBytes := syntheticPNG(t)
	nonImageBytes := []byte("not a PNG")
	for name, result := range map[string]ports.PersonalRoleToolResult{
		"invalid MIME":  {Allowed: true, ExitCode: 0, Output: base64.StdEncoding.EncodeToString(pngBytes), ImageMIMEType: "text/plain", ImageData: pngBytes},
		"non PNG bytes": {Allowed: true, ExitCode: 0, Output: base64.StdEncoding.EncodeToString(nonImageBytes), ImageMIMEType: "image/png", ImageData: nonImageBytes},
		"failed tool":   {Allowed: true, ExitCode: 1, Output: base64.StdEncoding.EncodeToString(pngBytes), ImageMIMEType: "image/png", ImageData: pngBytes},
		"not allowed":   {Allowed: false, ExitCode: 0, Output: base64.StdEncoding.EncodeToString(pngBytes), ImageMIMEType: "image/png", ImageData: pngBytes},
		"timed out":     {Allowed: true, ExitCode: -1, TimedOut: true, Output: base64.StdEncoding.EncodeToString(pngBytes), ImageMIMEType: "image/png", ImageData: pngBytes},
	} {
		t.Run(name, func(t *testing.T) {
			session := connectPersonalRole(t, []orchv1.PersonalRoleTool{{
				Name: "observe", Purpose: "Capture a view.", WhenToUse: "When visual context is needed.", Command: "capture",
				ImageOutputVersion: orchv1.PersonalRoleImageOutputVersionPNGBase64V1,
			}}, func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
				return result, nil
			})
			got, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "observe"})
			if err != nil || !got.IsError || len(got.Content) != 1 {
				t.Fatalf("failed image result = %+v, %v", got, err)
			}
			text := got.Content[0].(*mcp.TextContent).Text
			if result.Output != "" && strings.Contains(text, result.Output) {
				t.Fatalf("failed image payload leaked into text content: %s", text)
			}
		})
	}
}

func syntheticPNG(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestPersonalRoleMCPAcceptsAbsentArgumentsForNoArgumentTool(t *testing.T) {
	t.Parallel()
	var calls int
	var received ports.PersonalRoleToolCall
	session := connectPersonalRole(t, []orchv1.PersonalRoleTool{{
		Name: "version", Purpose: "Report a version.", WhenToUse: "When asked for the version.", Command: "printf ready",
	}}, func(_ context.Context, call ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		calls++
		received = call
		return ports.PersonalRoleToolResult{Allowed: true, Output: "ready"}, nil
	})

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "version"})
	if err != nil || result.IsError || calls != 1 || received.ToolName != "version" || len(received.Arguments) != 0 {
		t.Fatalf("no-argument call = %+v, %v; calls=%d received=%+v", result, err, calls, received)
	}
}

func TestPersonalRoleMCPTransportFailureFailsClosed(t *testing.T) {
	t.Parallel()
	session := connectPersonalRole(t, []orchv1.PersonalRoleTool{{Name: "write_file", Purpose: "Write.", WhenToUse: "When needed.", Command: "touch file", ChangesState: true}}, func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error) {
		return ports.PersonalRoleToolResult{}, errors.New("authority unavailable")
	})
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "write_file", Arguments: map[string]any{}})
	if err != nil || !result.IsError {
		t.Fatalf("unavailable authority result = %+v, %v", result, err)
	}
}
