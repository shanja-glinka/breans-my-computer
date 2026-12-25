package workruntime

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// memTools is a RoleToolStore in memory: the tools of the works and the decisions of the owners by fingerprint.
type memTools struct {
	mu        sync.Mutex
	byWork    map[string]map[string][]workrole.Tool
	decisions map[string]string
	owners    map[string]string
	calls     []workstate.ToolCall
	failStore error
}

func newMemTools() *memTools {
	return &memTools{byWork: map[string]map[string][]workrole.Tool{}, decisions: map[string]string{}, owners: map[string]string{}}
}

func (m *memTools) ReplaceRoleTools(_ context.Context, workID string, byRole map[string][]workrole.Tool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failStore != nil {
		return m.failStore
	}
	m.byWork[workID] = byRole
	return nil
}

func (m *memTools) RoleTools(_ context.Context, workID, roleKey string) ([]workstate.StoredTool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []workstate.StoredTool
	for work, byRole := range m.byWork {
		if workID != "" && work != workID {
			continue
		}
		for role, tools := range byRole {
			if roleKey != "" && role != roleKey {
				continue
			}
			for _, t := range tools {
				st := workstate.StoredTool{WorkID: work, OwnerID: m.owners[work], RoleKey: role, Tool: t, Digest: t.Fingerprint(), State: workstate.ToolAllowed}
				if d := m.decisions[m.owners[work]+"/"+t.Fingerprint()]; d != "" {
					st.State = d
				}
				out = append(out, st)
			}
		}
	}
	slices.SortFunc(out, func(a, b workstate.StoredTool) int {
		return strings.Compare(a.WorkID+"/"+a.RoleKey+"/"+a.Tool.Name, b.WorkID+"/"+b.RoleKey+"/"+b.Tool.Name)
	})
	return out, nil
}

func (m *memTools) ToolDecision(_ context.Context, ownerID, digest string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.decisions[ownerID+"/"+digest]; d != "" {
		return d, nil
	}
	return workstate.ToolAllowed, nil
}

func (m *memTools) DecideTool(_ context.Context, ownerID, digest string, allow bool, _ int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decisions[ownerID+"/"+digest] = workstate.ToolRefused
	if allow {
		m.decisions[ownerID+"/"+digest] = workstate.ToolAllowed
	}
	return nil
}

func (m *memTools) ToolOwners(context.Context, string) ([]string, error) { return nil, nil }

func (m *memTools) RecordToolCall(_ context.Context, workID, ex, role, name, digest, outcome string, at int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, workstate.ToolCall{WorkID: workID, ExecutionRequestID: ex, RoleKey: role, ToolName: name, Digest: digest, Outcome: outcome, CalledAtMs: at})
	return nil
}

func (m *memTools) ToolCalls(context.Context, string) ([]workstate.ToolCall, error) {
	return m.calls, nil
}

func echoAssemblyTool() workbridgev1.AssemblyRoleTool {
	return workbridgev1.AssemblyRoleTool{
		Name: "echo_text", Purpose: "Print a text.", WhenToUse: "When a text must be shown.", Command: "/bin/echo {text}",
		Arguments: []workbridgev1.AssemblyRoleToolArgument{{Name: "text", Description: "The text.", Required: true}},
	}
}

// TestRegisterAssemblyKeepsTheToolsOfTheRolesItCarries (IMPL-070 B5a): the tools the assembly answer carries are stored for the
// work by role, replaced at the next registration, and a role whose tools break the rules is left without any; without the store
// the tools are ignored and the registration is as it was.
func TestRegisterAssemblyKeepsTheToolsOfTheRolesItCarries(t *testing.T) {
	asm := developmentAssembly()
	image := echoAssemblyTool()
	image.Name = "capture_screen"
	image.ImageOutputVersion = workrole.ToolImageOutputVersionPNGBase64V1
	asm.Roles[1].Tools = []workbridgev1.AssemblyRoleTool{echoAssemblyTool(), image}
	bad := echoAssemblyTool()
	bad.Command = "echo {text}; rm x"
	asm.Roles[2].Tools = []workbridgev1.AssemblyRoleTool{bad}
	uc, _, _, _, _ := assemblyRig(t, asm)
	tools := newMemTools()
	uc.WithRoleTools(tools)
	if _, err := uc.Execute(context.Background(), RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9"}); err != nil {
		t.Fatal(err)
	}
	got := tools.byWork[testWorkID]
	if len(got["executor"]) != 2 || got["executor"][0].Name != "echo_text" || got["executor"][0].Command != "/bin/echo {text}" || len(got["executor"][0].Arguments) != 1 ||
		got["executor"][1].Name != "capture_screen" || got["executor"][1].ImageOutputVersion != workrole.ToolImageOutputVersionPNGBase64V1 {
		t.Fatalf("stored tools %+v", got)
	}
	if len(got["reviewer"]) != 0 || len(got["coordinator"]) != 0 {
		t.Fatalf("a role without valid tools holds some: %+v", got)
	}
	// Without the store the tools are ignored.
	plain, _, _, _, _ := assemblyRig(t, asm)
	if _, err := plain.Execute(context.Background(), RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9"}); err != nil {
		t.Fatalf("a registration without the tool store: %v", err)
	}
}
