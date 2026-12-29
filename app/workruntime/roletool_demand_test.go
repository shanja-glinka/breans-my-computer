package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestDemandOnlyInPrivateWorkWithKnownOrigin(t *testing.T) {
	t.Parallel()
	state := telegramWriteState()
	trusted := workstate.StoredTool{Foreign: new(false), Tool: workrole.Tool{Command: "workcore demand regions {phrase}", Variables: []string{clisupport.DemandKey, clisupport.DemandFolder}}}
	uc := new(RoleToolCalls)
	if uc.privateDemand(t.Context(), state, trusted) {
		t.Fatal("unknown audience")
	}
	uc.WithWorkAudience(telegramWriteAudience{})
	if uc.privateDemand(t.Context(), state, trusted) {
		t.Fatal("shared Work")
	}
	uc.WithWorkAudience(telegramWriteAudience{personal: true})
	if !uc.privateDemand(t.Context(), state, trusted) {
		t.Fatal("owner-only Work refused")
	}
	project := state
	project.Project = &work.Project{}
	if uc.privateDemand(t.Context(), project, trusted) {
		t.Fatal("project attempt admitted")
	}
	for _, bad := range []func(*workstate.StoredTool){
		func(s *workstate.StoredTool) { s.Foreign = nil },
		func(s *workstate.StoredTool) { s.Foreign = new(true) },
		func(s *workstate.StoredTool) { s.Tool.ChecksBatch = true },
		func(s *workstate.StoredTool) { s.Tool.Command = "workcore project run {phrase}" },
		func(s *workstate.StoredTool) { s.Tool.Variables = []string{"OTHER"} },
	} {
		mutant := trusted
		bad(&mutant)
		if uc.privateDemand(t.Context(), state, mutant) {
			t.Fatal("untrusted or unrelated tool admitted")
		}
	}
}

func TestDemandRefusesNativeFolderAccess(t *testing.T) {
	for _, place := range []ToolPlace{
		{},
		{Mode: workbridgev1.WorkspaceRead},
		{Mode: workbridgev1.WorkspaceWrite},
		{Mode: workbridgev1.WorkspaceNone, Folder: "private"},
	} {
		if place.AllowsDemand() {
			t.Fatal("folder access or unknown state accepted")
		}
	}
	if !(ToolPlace{Mode: workbridgev1.WorkspaceNone}).AllowsDemand() {
		t.Fatal("folderless turn refused")
	}
}
