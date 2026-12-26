package workruntime

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestTheComputerNamesTheWorkInEveryAssemblyFetch (IMPL-071, D-138): the registration of a work, its reconfiguration (the
// "update the work" path, the same RegisterAssembly call with the same work) and the preparation of a creation each fetch the
// revision for their work, so Core can answer the take-over role by that work's frozen cooperator prompt.
func TestTheComputerNamesTheWorkInEveryAssemblyFetch(t *testing.T) {
	ctx := context.Background()
	uc, r, src, folders, _ := assemblyRig(t, chatAssembly())

	if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-1"}); err != nil {
		t.Fatalf("register: %v", err)
	}
	r.confirmRegistrations(t)
	if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-2", OwnerID: "owner", Revision: "asm-2"}); err != nil {
		t.Fatalf("reconfigure: %v", err)
	}
	want := []assemblyAsk{{workID: testWorkID, revision: "asm-1"}, {workID: testWorkID, revision: "asm-2"}}
	if !reflect.DeepEqual(src.asked, want) {
		t.Fatalf("the registration and the reconfiguration asked %+v, want %+v", src.asked, want)
	}

	create := NewCreateFromRevision(src, uc, folders, NewCapabilityCheck())
	if _, err := create.Prepare(ctx, "work-3", "owner", "asm-3", ports.HostCapabilities{Known: true, LoginKnown: true}, workbridgev1.ProjectFolder{}, false); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if got := src.asked[len(src.asked)-1]; got != (assemblyAsk{workID: "work-3", revision: "asm-3"}) {
		t.Fatalf("the preparation of a creation asked %+v, want its work and revision", got)
	}
}
