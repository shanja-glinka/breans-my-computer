package workparticipantmcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
)

var _ ports.PersonalRoleToolServerFactory = Factory{}

const (
	personalRoleTextResponseBytes  = 128 << 10
	personalRoleImageResponseBytes = 8 << 20
	personalRoleImagePixelsMax     = 16 << 20
)

// StartPersonalRole serves only the enumerated tools frozen for one personal Messenger task.
func (Factory) StartPersonalRole(ctx context.Context, tools []orchv1.PersonalRoleTool, call func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error)) (ports.ToolSession, error) {
	if ctx == nil || call == nil || len(tools) == 0 || len(tools) > orchv1.PersonalRoleToolsMax {
		return nil, errors.New("personal role MCP is unavailable")
	}
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		if tool.Name == "" || len(tool.Name) > workskillv1.MaxToolName || tool.ImageOutputVersion < 0 ||
			tool.ImageOutputVersion > orchv1.PersonalRoleImageOutputVersionPNGBase64V1 ||
			(tool.ImageOutputVersion != 0 && (tool.ChecksResult || tool.ChecksBatch)) {
			return nil, errors.New("personal role MCP tool list is invalid")
		}
		if _, ok := seen[tool.Name]; ok {
			return nil, errors.New("personal role MCP tool list is invalid")
		}
		seen[tool.Name] = struct{}{}
	}
	var listenerConfig net.ListenConfig
	listener, err := listenerConfig.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		_ = listener.Close()
		return nil, err
	}
	token := hex.EncodeToString(key)
	address := "http://" + listener.Addr().String() + "/mcp"
	handler := personalRoleServer(tools, call)
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/mcp" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodPost {
				controller := http.NewResponseController(w)
				_ = controller.SetReadDeadline(time.Now().Add(5 * time.Second))
				raw, readErr := io.ReadAll(io.LimitReader(r.Body, maxHTTPRequestBytes+1))
				if readErr != nil || len(raw) > maxHTTPRequestBytes {
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				_ = controller.SetReadDeadline(time.Time{})
				r.Body = io.NopCloser(bytes.NewReader(raw))
			}
			w.Header().Set("Cache-Control", "no-store")
			handler.ServeHTTP(w, withRequestLife(r))
		}),
	}
	s := &session{address: address, token: token, server: server, listener: listener}
	go func() { _ = server.Serve(listener) }()
	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()
	return s, nil
}

func personalRoleServer(tools []orchv1.PersonalRoleTool, call func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error)) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: ports.PersonalRoleMCPName, Version: "1"}, nil)
	catalog := richcheckmcp.NewCatalog()
	srv.AddReceivingMiddleware(endWithRequest, richcheckmcp.ObserveCalls("personal_role", catalog))
	budget := &personalRoleInvocationBudget{}
	for _, frozen := range tools {
		tool := frozen
		schema := personalRoleToolSchema(tool)
		description := strings.TrimSpace(tool.Purpose + "\nWhen to use: " + tool.WhenToUse)
		// Codex auto approval runs a tool only when destructiveHint and openWorldHint are explicitly false (or
		// readOnlyHint is true); destructiveHint=true or a missing hint needs approval and is refused under the
		// global "never" policy. The hints are therefore explicit false pointers for every tool, matching the
		// Work role-tool path (workAnnotations). readOnlyHint stays truthful. They are not the authorization
		// boundary: the owner's explicit role binding, the per-call current-binding recheck and the host
		// checks decide whether a state-changing command runs.
		annotations := &mcp.ToolAnnotations{ReadOnlyHint: !tool.ChangesState, DestructiveHint: new(bool), IdempotentHint: false, OpenWorldHint: new(bool)}
		catalog.Add(tool.Name)
		srv.AddTool(&mcp.Tool{Name: tool.Name, Description: description, InputSchema: schema, Annotations: annotations}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if !budget.Begin() {
				return personalRoleError("tool_budget_exhausted", "This turn reached its bounded role tool call budget."), nil
			}
			raw := bytes.TrimSpace(req.Params.Arguments)
			if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
				raw = []byte("{}")
			}
			if len(raw) > workskillv1.MaxCallArgsBytes || !validSchemaArguments(raw, schema) {
				return budget.Finish(personalRoleError("invalid_arguments", "The call does not match the frozen role tool schema.")), nil
			}
			var arguments map[string]string
			if err := json.Unmarshal(raw, &arguments); err != nil || arguments == nil {
				return budget.Finish(personalRoleError("invalid_arguments", "Role tool arguments must be text values.")), nil
			}
			result, err := call(ctx, ports.PersonalRoleToolCall{ToolName: tool.Name, Arguments: arguments})
			if err != nil {
				result = ports.PersonalRoleToolResult{Code: "role_authority_unavailable", Message: "The current role permission could not be checked, so the command was not run."}
			}
			var image *mcp.ImageContent
			if tool.ImageOutputVersion != 0 {
				// Image-mode stdout is a typed envelope, never a text result; even malformed or failed output must not expose its base64.
				result.Output = ""
				if tool.ImageOutputVersion == orchv1.PersonalRoleImageOutputVersionPNGBase64V1 && result.Allowed && result.Code == "" &&
					result.ExitCode == 0 && !result.Truncated && !result.TimedOut && !result.StopFailed && !result.StopUnproven {
					if validPersonalRoleImage(result.ImageMIMEType, result.ImageData) {
						image = &mcp.ImageContent{Data: result.ImageData, MIMEType: result.ImageMIMEType}
					} else {
						result.Code = "image_result_invalid"
						result.Message = "The image tool did not return a valid PNG result."
					}
				}
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				return budget.Finish(personalRoleError("invalid_response", "The role tool returned an unreadable result.")), nil
			}
			content := []mcp.Content{&mcp.TextContent{Text: string(encoded)}}
			if image != nil {
				content = append(content, image)
			}
			isError := !result.Allowed || result.Code != ""
			if tool.ImageOutputVersion != 0 && (result.ExitCode != 0 || result.Truncated || result.TimedOut || result.StopFailed || result.StopUnproven) {
				isError = true
			}
			return budget.Finish(&mcp.CallToolResult{IsError: isError, Content: content}), nil
		})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxHTTPRequestBytes})
}

type personalRoleInvocationBudget struct {
	mu       sync.Mutex
	calls    int
	returned int
}

func (b *personalRoleInvocationBudget) Begin() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls >= workskillv1.MaxCallsPerAttempt || b.returned >= 8<<20 {
		return false
	}
	b.calls++
	return true
}

func (b *personalRoleInvocationBudget) Finish(result *mcp.CallToolResult) *mcp.CallToolResult {
	if result == nil {
		result = personalRoleError("invalid_response", "The personal role tool returned no result.")
	}
	encoded, _ := json.Marshal(result.Content)
	responseLimit := personalRoleTextResponseBytes
	for _, content := range result.Content {
		if _, ok := content.(*mcp.ImageContent); ok {
			responseLimit = personalRoleImageResponseBytes
			break
		}
	}
	b.mu.Lock()
	if len(encoded) > responseLimit || b.returned+len(encoded) > personalRoleImageResponseBytes {
		result = personalRoleError("tool_output_too_large", "The role tool output exceeded the allowed response size.")
		encoded, _ = json.Marshal(result.Content)
	}
	b.returned += len(encoded)
	b.mu.Unlock()
	return result
}

func validPersonalRoleImage(mimeType string, data []byte) bool {
	if mimeType != "image/png" || len(data) == 0 || int64(len(data)) > attachment.MaxImageBytes || http.DetectContentType(data[:min(len(data), 512)]) != "image/png" {
		return false
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > personalRoleImagePixelsMax {
		return false
	}
	_, err = png.Decode(bytes.NewReader(data))
	return err == nil
}

func personalRoleToolSchema(tool orchv1.PersonalRoleTool) map[string]any {
	properties := make(map[string]any, len(tool.Arguments))
	required := make([]string, 0, len(tool.Arguments))
	for _, argument := range tool.Arguments {
		properties[argument.Name] = map[string]any{"type": "string", "description": argument.Description}
		if argument.Required {
			required = append(required, argument.Name)
		}
	}
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func personalRoleError(code, message string) *mcp.CallToolResult {
	raw, _ := json.Marshal(ports.PersonalRoleToolResult{Code: code, Message: message})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}
