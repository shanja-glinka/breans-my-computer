package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

func TestDemandRegistrationKeepsTheNamesAndOrigin(t *testing.T) {
	t.Parallel()
	tool := workbridgev1.AssemblyRoleTool{Name: "demand_regions", Purpose: "Wordstat", WhenToUse: "Check demand", Command: "workcore demand regions {phrase}", Variables: []string{clisupport.DemandKey, clisupport.DemandFolder}, Arguments: []workbridgev1.AssemblyRoleToolArgument{{Name: "phrase", Description: "Public phrase", Required: true}}, Foreign: new(false)}
	asm := workbridgev1.AssemblyResponse{Roles: []workbridgev1.AssemblyRole{{Key: "analyst", Tools: []workbridgev1.AssemblyRoleTool{tool}}}}
	tools, marks := roleToolsOf(asm)
	if len(marks) != 0 || len(tools["analyst"]) != 1 || !clisupport.DemandVariables(tools["analyst"][0].Variables) {
		t.Fatal(tools, marks)
	}
	tool.Variables[1] = "OTHER"
	if tools, _ := roleToolsOf(asm); len(tools) != 0 {
		t.Fatal("unapproved selection kept", tools)
	}
}
