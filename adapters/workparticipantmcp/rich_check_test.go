package workparticipantmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// TestEveryWorkCatalogOffersRichCheckBesideTheSkills pins D-183 item 5 for Work: the roles, the cooperator and the representative
// (every catalog version and every option of work_prepare) can check the look of a message and of a window, and the work core
// never sees the call.
func TestEveryWorkCatalogOffersRichCheckBesideTheSkills(t *testing.T) {
	t.Parallel()
	var core atomic.Int32
	call := func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		core.Add(1)
		return ports.WorkParticipantResponse{Status: "pending", Effect: "none"}, nil
	}
	roleTool := func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		core.Add(1)
		return ports.WorkParticipantResponse{Status: "applied", Effect: "none"}, nil
	}
	starts := map[string]func(context.Context) (ports.WorkParticipantToolSession, error){
		"v1": func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
			return (Factory{}).Start(ctx, call)
		},
		"v1 with files": func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
			return (Factory{}).StartWithFiles(ctx, call, nil)
		},
		"v2": func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
			return (Factory{}).StartWithRoleTools(ctx, call, roleTool)
		},
		"journal": func(ctx context.Context) (ports.WorkParticipantToolSession, error) {
			return (Factory{}).StartWithOptions(ctx, call, roleTool, ports.WorkToolOptions{Files: true, Decisions: true, Handoff: true})
		},
	}
	for name, start := range starts {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			server, err := start(ctx)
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
			listed, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range listed.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Contains(names, producttools.OpRichCheck) {
				t.Fatalf("the tools %v omit rich_check", names)
			}
			for _, skill := range workskillv1.SkillNamesV1() {
				if !slices.Contains(names, skill) {
					t.Fatalf("the skill %s is gone: %v", skill, names)
				}
			}
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: producttools.OpRichCheck, Arguments: map[string]any{"markdown": "answer ||42||"}})
			if err != nil || res.IsError {
				t.Fatalf("call: %v %+v", err, res)
			}
			var out struct {
				OK bool `json:"ok"`
			}
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil || !out.OK {
				t.Fatalf("answer %s, err %v", res.Content[0].(*mcp.TextContent).Text, err)
			}
			if core.Load() != 0 {
				t.Fatal("the work core saw the check")
			}
		})
	}
}
