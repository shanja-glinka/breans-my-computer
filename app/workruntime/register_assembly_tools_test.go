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
	foreign   map[string][]workstate.RoleToolKey
	decisions map[string]string
	owners    map[string]string
	calls     []workstate.ToolCall
	stale     []workstate.WorkRevision
	failStore error
	beginErr  error
}

func newMemTools() *memTools {
	return &memTools{byWork: map[string]map[string][]workrole.Tool{}, foreign: map[string][]workstate.RoleToolKey{}, decisions: map[string]string{}, owners: map[string]string{}}
}

func (m *memTools) ReplaceRoleTools(_ context.Context, workID string, byRole map[string][]workrole.Tool, foreign ...workstate.RoleToolKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failStore != nil {
		return m.failStore
	}
	m.byWork[workID] = byRole
	m.foreign[workID] = slices.Clone(foreign)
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
				foreign := new(slices.Contains(m.foreign[work], workstate.RoleToolKey{RoleKey: role, Name: t.Name}))
				if slices.Contains(m.foreign[work], workstate.RoleToolKey{RoleKey: role, Name: t.Name, Unclassified: true}) {
					foreign = nil
				}
				st := workstate.StoredTool{WorkID: work, OwnerID: m.owners[work], RoleKey: role, Tool: t, Digest: t.Fingerprint(), State: workstate.ToolAllowed, Foreign: foreign}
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

func (m *memTools) MarkRoleToolTrusted(context.Context, string, string, string) error { return nil }

func (m *memTools) SetRoleToolsStale(_ context.Context, workID string, stale bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stale = slices.DeleteFunc(m.stale, func(w workstate.WorkRevision) bool { return w.WorkID == workID })
	if stale {
		m.stale = append(m.stale, workstate.WorkRevision{WorkID: workID, Revision: "asm-9"})
	}
	return nil
}

func (m *memTools) StaleRoleTools(context.Context, string) ([]workstate.WorkRevision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.stale), nil
}

func (m *memTools) ToolDecision(_ context.Context, ownerID, digest string) (string, error) {
	return m.localDecision(ownerID, digest), nil
}

func (m *memTools) localDecision(ownerID, digest string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d := m.decisions[ownerID+"/"+digest]; d != "" {
		return d
	}
	return workstate.ToolAllowed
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

// TestCommandsWithheldFromAnEarlierProgramComeWithItsUpdate (D-233 item 5): Core leaves the commands of other people out of its answer to a program that
// cannot ask before it runs one. Once Core knows the updated program, the running work gets them, marked as foreign, and a repeated registration of
// the same revision is the one it was, although the answer now names a check of the batch.
func TestCommandsWithheldFromAnEarlierProgramComeWithItsUpdate(t *testing.T) {
	own := echoAssemblyTool()
	asm := developmentAssembly()
	asm.Roles[1].Tools = []workbridgev1.AssemblyRoleTool{own}
	uc, _, src, _, _ := assemblyRig(t, asm)
	tools := newMemTools()
	uc.WithRoleTools(tools)
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9"}
	if _, err := uc.Execute(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if err := uc.RefreshTools(t.Context()); err != nil || len(tools.byWork[testWorkID]["executor"]) != 1 || len(tools.stale) != 1 {
		t.Fatalf("an answer that says nothing about the authors settled the work: %+v, %v", tools.stale, err)
	}
	foreign := echoAssemblyTool()
	foreign.Name, foreign.Foreign, foreign.ChecksBatch, foreign.Arguments, foreign.Command = "check_all", new(true), true, nil, "/bin/echo ok"
	own.Foreign = new(false)
	src.mu.Lock()
	src.resp.ToolsClassified, src.resp.Roles[1].Tools = true, []workbridgev1.AssemblyRoleTool{own, foreign}
	src.mu.Unlock()
	if err := uc.RefreshTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := tools.byWork[testWorkID]["executor"]; len(got) != 2 || got[1].Name != foreign.Name || len(tools.stale) != 0 ||
		!slices.Equal(tools.foreign[testWorkID], []workstate.RoleToolKey{{RoleKey: "executor", Name: foreign.Name}}) {
		t.Fatalf("tools %+v, marks %+v, left %+v", got, tools.foreign[testWorkID], tools.stale)
	}
	req.CommandID = "register-2"
	if _, err := uc.Execute(t.Context(), req); err != nil {
		t.Fatalf("the repeated registration of the same revision: %v", err)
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
	image.Foreign = new(true)
	own := echoAssemblyTool()
	own.Foreign = new(false)
	unsaid := echoAssemblyTool() // an older server says nothing about the author
	unsaid.Name = "echo_unsaid"
	asm.Roles[1].Tools = []workbridgev1.AssemblyRoleTool{own, image, unsaid}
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
	if len(got["executor"]) != 3 || got["executor"][0].Name != "echo_text" || got["executor"][0].Command != "/bin/echo {text}" || len(got["executor"][0].Arguments) != 1 ||
		got["executor"][1].Name != "capture_screen" || got["executor"][1].ImageOutputVersion != workrole.ToolImageOutputVersionPNGBase64V1 {
		t.Fatalf("stored tools %+v", got)
	}
	if len(got["reviewer"]) != 0 || len(got["coordinator"]) != 0 {
		t.Fatalf("a role without valid tools holds some: %+v", got)
	}
	want := []workstate.RoleToolKey{{RoleKey: "executor", Name: image.Name}, {RoleKey: "executor", Name: unsaid.Name, Unclassified: true}}
	if marks := tools.foreign[testWorkID]; !slices.Equal(marks, want) {
		t.Fatalf("marked commands in registration: %+v, want %+v", marks, want)
	}
	// Without the store the tools are ignored.
	plain, _, _, _, _ := assemblyRig(t, asm)
	if _, err := plain.Execute(context.Background(), RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9"}); err != nil {
		t.Fatalf("a registration without the tool store: %v", err)
	}
}
