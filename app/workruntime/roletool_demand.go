package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// privateDemand admits the fixed, isolated reader only for a trusted role
// in the owner's private Work. The usual permit and tool journal still apply.
func (uc *RoleToolCalls) privateDemand(ctx context.Context, state work.State, stored workstate.StoredTool) bool {
	t := stored.Tool
	if state.Project != nil || stored.Foreign == nil || *stored.Foreign || state.Trial.Active() || t.ChangesState || t.ChecksResult || t.ChecksBatch || t.ImageOutputVersion != 0 {
		return false
	}
	argv, err := t.Argv()
	return err == nil && clisupport.DemandTemplate(argv, t.Variables) && uc.ownerAudience(ctx, state.Work.ID, true)
}

// AllowsDemand requires a folderless turn. Native providers can read a granted
// folder without passing through the attachment journal.
func (p ToolPlace) AllowsDemand() bool {
	return p.Mode == workbridgev1.WorkspaceNone && p.Folder == ""
}
