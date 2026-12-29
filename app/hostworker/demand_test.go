package hostworker

import (
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

func TestDemandOnlyAllowsThreeCallsBeforeOpeningTheRegistry(t *testing.T) {
	names := []string{clisupport.DemandKey, clisupport.DemandFolder}
	for _, argv := range [][]string{
		{"workcore", "demand", "top", "red boots", "all", "30"},
		{"workcore", "demand", "trend", "red boots", "all", "month"},
		{"workcore", "demand", "regions", "red boots"},
	} {
		a, err := variableRoleArgs(argv, names)
		if err != nil || a.Op != "run" || !slices.Equal(a.Argv, argv) || !slices.Equal(a.Names, names) {
			t.Fatalf("unexpected call: %+v, %v", a, err)
		}
		if _, err := variableRoleArgs(argv, []string{clisupport.DemandKey, "OTHER"}); err == nil {
			t.Fatal("accepted a different variable")
		}
	}
	for _, argv := range [][]string{
		{"workcore", "demand", "regions", "red boots", "extra"},
		{"workcore", "demand", "export", "red boots"},
		{"workcore", "demand", "top", "red boots"},
		{"workcore", "project", "show"},
	} {
		if _, err := variableRoleArgs(argv, names); err == nil {
			t.Fatalf("accepted %q", argv)
		}
	}
	p := &registryProbe{}
	if _, err := demandNames(p); err == nil || !strings.Contains(err.Error(), clisupport.DemandKey) || !strings.Contains(err.Error(), "My Computer → What it can do → Variables") || p.reads != 1 || p.opens != 0 {
		t.Fatal("missing key must stop at the public list")
	}
}
