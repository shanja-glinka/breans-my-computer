package roletoolrun

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

func TestDemandBindsOriginalRequestOnlyForPersonalHelper(t *testing.T) {
	const command = `"workcore" 'demand' top {phrase} {region} {count}`
	parent := &orchv1.LoopParent{TaskID: "owner-request", Workspace: true}
	ctx, refusal := BindSkillCall(t.Context(), command, parent)
	if refusal != "" || DemandRequest(ctx) != parent.TaskID || orchv1.PersonalAction(command) || orchv1.PersonalAction("workcore demand regions {phrase}") {
		t.Fatal("lost request or made demand personal-only")
	}
	if _, why := BindSkillCall(t.Context(), command, nil); why == "" {
		t.Fatal("missing parent allowed")
	}
}
