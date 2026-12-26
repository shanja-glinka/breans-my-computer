package modelapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type content struct {
	text string
	data []byte
	mime string
}

func (c content) bytes() int { return len(c.text) + base64.StdEncoding.EncodedLen(len(c.data)) }

func preparedInput(turn ports.Turn, images bool) ([]content, error) {
	out := []content{{text: turn.UserPrompt}}
	remaining := maxRequestBytes/2 - len(turn.SystemPrompt) - len(turn.UserPrompt)
	for _, p := range turn.Prepared {
		message := strings.TrimSpace(p.Note + "\n" + p.DocumentText)
		if p.ImagePath != "" && !images {
			message += "\nИзображение недоступно выбранной модели."
		}
		if message != "" {
			out = append(out, content{text: message})
			remaining -= len(message)
		}
		if p.ImagePath == "" || !images {
			continue
		}
		image, err := preparedImage(turn.Workdir, p.ImagePath, min(5<<20, max(0, remaining/4*3)))
		if err != nil {
			return nil, err
		}
		out = append(out, image)
		remaining -= image.bytes()
	}
	if remaining < 0 {
		return nil, errBounds
	}
	return out, nil
}

func preparedImage(workdir, path string, limit int) (content, error) {
	const unavailable = "model API prepared image is unavailable"
	if !filepath.IsAbs(workdir) || !filepath.IsAbs(path) {
		return content{}, errors.New(unavailable)
	}
	rel, err := filepath.Rel(workdir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return content{}, errors.New(unavailable)
	}
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return content{}, errors.New(unavailable)
	}
	defer root.Close() //nolint:errcheck // read-only descriptor
	info, err := root.Stat(rel)
	if err != nil || !info.Mode().IsRegular() {
		return content{}, errors.New(unavailable)
	}
	if info.Size() > int64(limit) {
		return content{}, errBounds
	}
	f, err := root.Open(rel)
	if err != nil {
		return content{}, errors.New(unavailable)
	}
	defer f.Close() //nolint:errcheck // read-only descriptor
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return content{}, errors.New(unavailable)
	}
	mime := http.DetectContentType(data)
	if len(data) > limit || !imageMIME(mime) {
		return content{}, errors.New(unavailable)
	}
	return content{data: data, mime: mime}, nil
}

func imageMIME(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

type toolEndpoint struct {
	address, token     string
	required, optional []string
	images             bool
}

type toolDefinition struct {
	name, description string
	schema            map[string]any
	session           *mcp.ClientSession
	dynamic           func(context.Context, toolCall) (toolResult, error)
	images            bool
}

type toolSet struct {
	stopDiscovery  context.CancelFunc
	transport      *http.Transport
	sessions       []*mcp.ClientSession
	defs           map[string]toolDefinition
	seen           map[string]bool
	remaining      int
	images         int
	remainingCalls int
}

func openTools(ctx context.Context, turn ports.Turn, vision bool) (*toolSet, error) {
	endpoints, err := toolEndpoints(turn, vision)
	if err != nil {
		return nil, err
	}
	// Stateless Work tools send their response headers only after the operation is complete.
	headerTimeout := 45 * time.Second
	if turn.WorkSkillMCPAddress != "" {
		headerTimeout = workskillv1.MaxToolRequestTimeout
	}
	set := &toolSet{
		transport: &http.Transport{ResponseHeaderTimeout: headerTimeout, IdleConnTimeout: 15 * time.Second},
		defs:      make(map[string]toolDefinition), seen: make(map[string]bool),
		remaining: min(int(producttools.MaxResultBytes), turn.ProcessOutputLimit()), images: ports.ToolImageBudgetBytes, remainingCalls: maxToolCalls,
	}
	if err := set.discover(ctx, endpoints); err != nil {
		set.close()
		return nil, err
	}
	return set, nil
}

// discover overlaps only local MCP initialization and listing. The endpoint
// count is bounded by the fixed transports below. Each session has its own
// credentials and definitions. Calls still use the one ordered turn budget.
func (s *toolSet) discover(ctx context.Context, endpoints []toolEndpoint) error {
	switch len(endpoints) {
	case 0:
		return nil
	case 1:
		return s.addEndpoint(ctx, endpoints[0])
	}
	ctx, cancel := context.WithCancel(ctx)
	s.stopDiscovery = cancel
	parts := make([]toolSet, len(endpoints))
	var group sync.WaitGroup
	for i, endpoint := range endpoints {
		group.Go(func() {
			part := &parts[i]
			part.transport, part.defs = s.transport, make(map[string]toolDefinition)
			if err := part.addEndpoint(ctx, endpoint); err != nil {
				cancel()
			}
		})
	}
	group.Wait()
	// Transfer all sessions first so that even a duplicate or an interrupted
	// listing closes every connection, including those that finished later.
	for i := range parts {
		s.sessions = append(s.sessions, parts[i].sessions...)
	}
	if ctx.Err() != nil {
		return errTools
	}
	for i := range parts {
		for name, def := range parts[i].defs {
			if _, exists := s.defs[name]; exists {
				return errTools
			}
			s.defs[name] = def
		}
	}
	return nil
}

func toolEndpoints(turn ports.Turn, vision bool) ([]toolEndpoint, error) {
	for _, validate := range []func(ports.Turn) error{
		ports.ValidateWorkSkillTransport, ports.ValidatePersonalRoleTransport, ports.ValidateAssistantTransport, ports.ValidateTelegramTransport,
	} {
		if validate(turn) != nil {
			return nil, errTools
		}
	}
	var out []toolEndpoint
	switch turn.Tools {
	case "", "none", producttools.RichCheckPolicy, producttools.FactsPolicy:
		if turn.MCPAddress != "" || turn.MCPToken != "" {
			return nil, errTools
		}
	case producttools.Catalog:
		out = append(out, toolEndpoint{
			address: turn.MCPAddress, token: turn.MCPToken, images: vision,
			required: []string{"list_resources", "read_message", "read_attachment"},
			optional: []string{producttools.OpRecordMemory, producttools.OpWorkPortfolio, producttools.OpRichCheck},
		})
	default:
		return nil, errTools
	}
	if turn.WorkSkillMCPAddress != "" {
		out = append(out, toolEndpoint{
			address: turn.WorkSkillMCPAddress, token: turn.WorkSkillMCPToken,
			required: turn.WorkSkillNames, optional: []string{producttools.OpRichCheck}, images: vision && turn.WorkToolImages,
		})
	}
	if turn.PersonalRoleMCPAddress != "" {
		out = append(out, toolEndpoint{
			address: turn.PersonalRoleMCPAddress, token: turn.PersonalRoleMCPToken,
			required: ports.PersonalRoleToolNames(turn.PersonalRoleTools), images: vision && turn.AdmitsToolImages(),
		})
	}
	if turn.AssistantMCPAddress != "" {
		out = append(out, toolEndpoint{address: turn.AssistantMCPAddress, token: turn.AssistantMCPToken, required: turn.AssistantTools})
	}
	if turn.TelegramMCPAddress != "" {
		out = append(out, toolEndpoint{address: turn.TelegramMCPAddress, token: turn.TelegramMCPToken, required: turn.TelegramTools})
	}
	if turn.RichCheckAddress != "" || turn.RichCheckToken != "" || turn.Tools == producttools.RichCheckPolicy || turn.Tools == producttools.FactsPolicy {
		required := []string{producttools.OpRichCheck}
		if turn.Tools == producttools.FactsPolicy {
			required = append(required, producttools.OpReadPage, producttools.OpCite)
		}
		out = append(out, toolEndpoint{address: turn.RichCheckAddress, token: turn.RichCheckToken, required: required})
	}
	if turn.ComputerHelpAddress != "" || turn.ComputerHelpToken != "" {
		out = append(out, toolEndpoint{address: turn.ComputerHelpAddress, token: turn.ComputerHelpToken, required: []string{"computer_help"}})
	}
	return out, nil
}

func (s *toolSet) addEndpoint(ctx context.Context, endpoint toolEndpoint) error {
	u, err := url.Parse(endpoint.address)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || endpoint.token == "" {
		return errTools
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "breans-model-api", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint.address, MaxRetries: -1, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{CheckRedirect: refuseRedirect, Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != u.String() {
				return nil, errTools
			}
			if req.Method == http.MethodDelete {
				ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
				defer cancel()
				req = req.Clone(ctx)
			} else {
				req = req.Clone(req.Context())
			}
			req.Header.Set("Authorization", "Bearer "+endpoint.token)
			resp, err := s.transport.RoundTrip(req)
			return boundedResponse(resp, err, maxResponseBytes)
		})},
	}, nil)
	if err != nil {
		return errTools
	}
	s.sessions = append(s.sessions, session)

	discovered := map[string]bool{}
	count := 0
	for tool, err := range session.Tools(ctx, nil) {
		count++
		if err != nil || count > maxToolCalls {
			return errTools
		}
		if !slices.Contains(endpoint.required, tool.Name) && !slices.Contains(endpoint.optional, tool.Name) {
			continue
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil || len(raw) > 256<<10 || discovered[tool.Name] {
			return errTools
		}
		var schema map[string]any
		if json.Unmarshal(raw, &schema) != nil || schema["type"] != "object" {
			return errTools
		}
		if _, exists := s.defs[tool.Name]; exists {
			return errTools
		}
		discovered[tool.Name] = true
		s.defs[tool.Name] = toolDefinition{name: tool.Name, description: tool.Description, schema: schema, session: session, images: endpoint.images}
	}
	for _, name := range endpoint.required {
		if !discovered[name] {
			return errTools
		}
	}
	return nil
}

func (s *toolSet) definitions() []toolDefinition {
	out := make([]toolDefinition, 0, len(s.defs))
	for _, name := range slices.Sorted(maps.Keys(s.defs)) {
		out = append(out, s.defs[name])
	}
	return out
}

func (s *toolSet) close() {
	for _, session := range s.sessions {
		_ = session.Close()
	}
	if s.stopDiscovery != nil {
		s.stopDiscovery()
	}
	if s.transport != nil {
		s.transport.CloseIdleConnections()
	}
}

type toolCall struct {
	id, name  string
	arguments json.RawMessage
}

type toolResult struct {
	parts  []content
	failed bool
}

func (s *toolSet) invoke(ctx context.Context, calls []toolCall) ([]toolResult, error) {
	if len(calls) == 0 || len(calls) > s.remainingCalls {
		return nil, errBounds
	}
	// Validate the full batch before any host effects.
	for _, call := range calls {
		if _, ok := s.defs[call.name]; call.id == "" || len(call.id) > 256 || s.seen[call.id] || !ok {
			return nil, errTools
		}
		s.seen[call.id] = true
	}
	s.remainingCalls -= len(calls)
	out := make([]toolResult, 0, len(calls))
	for _, call := range calls {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, err := s.call(ctx, call)
		if err != nil {
			return nil, err
		}
		out = append(out, result)
	}
	return out, nil
}

func (s *toolSet) call(ctx context.Context, call toolCall) (toolResult, error) {
	def := s.defs[call.name]
	maxBytes := workskillv1.MaxCallArgsBytes
	switch {
	case def.dynamic != nil:
		maxBytes = loopv1.MaxArgumentsBytes
	case call.name == producttools.OpRichCheck:
		maxBytes = producttools.MaxRichCheckArgsBytes
	}
	var args map[string]json.RawMessage
	if len(call.arguments) > maxBytes || json.Unmarshal(call.arguments, &args) != nil || args == nil {
		return toolResult{parts: []content{{text: "Invalid tool arguments"}}, failed: true}, nil
	}
	if def.dynamic != nil {
		result, err := def.dynamic(ctx, call)
		for _, part := range result.parts {
			s.remaining -= part.bytes()
		}
		if s.remaining < 0 {
			return toolResult{}, errBounds
		}
		return result, err
	}
	result, err := def.session.CallTool(ctx, &mcp.CallToolParams{Name: call.name, Arguments: call.arguments})
	if err != nil || result == nil {
		// Delivery may have happened. End the loop without retrying the call.
		return toolResult{}, errTools
	}
	out := toolResult{failed: result.IsError}
	for _, block := range result.Content {
		switch b := block.(type) {
		case *mcp.TextContent:
			out.parts = append(out.parts, content{text: b.Text})
			s.remaining -= len(b.Text)
		case *mcp.ImageContent:
			if def.images && imageMIME(b.MIMEType) && len(b.Data) > 0 && len(b.Data) <= 5<<20 && http.DetectContentType(b.Data) == b.MIMEType {
				image := content{data: b.Data, mime: b.MIMEType}
				s.images -= image.bytes()
				out.parts = append(out.parts, image)
			} else {
				out.parts = append(out.parts, content{text: "Image content is unavailable to this model"})
				s.remaining -= len(out.parts[len(out.parts)-1].text)
			}
		}
	}
	if len(out.parts) == 0 {
		out.parts = []content{{text: "Tool returned no content"}}
	}
	if s.remaining < 0 || s.images < 0 {
		return toolResult{}, errBounds
	}
	return out, nil
}
