package roletoolrun_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// TestOpeningTheBindingTellsWhetherTheRoleReturnsImages (IMPL-073 E1): the opening of an attempt's binding says the role of the attempt holds a tool
// that returns a PNG only when it does on this computer, so the host gives the image allowance and keeps no CLI session for that attempt alone. A role
// with text tools only, a role whose image tool the owner refused, a role without tools and a work core that is not given the tools say no; a
// repeated opening says the same.
func TestOpeningTheBindingTellsWhetherTheRoleReturnsImages(t *testing.T) {
	r := newToolRig(t)
	ctx := context.Background()
	lead := r.attempt(t, "lead", "ex-lead")
	bob := r.attempt(t, "bob", "ex-bob")
	withTools := workruntime.NewSkills(r.store).WithClock(clock.NewSystem()).WithRoleTools(r.store)
	open := func(skills *workruntime.Skills, b workskillv1.Binding) bool {
		t.Helper()
		opened, err := skills.Open(ctx, b, workskillv1.CatalogVersionV2, workskillv1.SkillNamesV2())
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		return opened.RoleImageOutput
	}
	text := echoTool("/bin/echo {text}")
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {text}}); err != nil {
		t.Fatal(err)
	}
	if open(withTools, lead) {
		t.Fatal("a role with a text tool only is said to return images")
	}
	shot := workrole.Tool{Name: "screen_image", Purpose: "Show the screen.", WhenToUse: "When the screen must be seen.", Command: "/usr/sbin/screencapture -x", ImageOutputVersion: workrole.ToolImageOutputVersionPNGBase64V1}
	if err := r.store.ReplaceRoleTools(ctx, workID, map[string][]workrole.Tool{"member": {text, shot}}); err != nil {
		t.Fatal(err)
	}
	first := open(withTools, lead)
	if again := open(withTools, lead); !first || !again {
		t.Fatalf("a role with an image tool is not said to return images: first %t, repeated %t", first, again)
	}
	if open(withTools, bob) {
		t.Fatal("a role without tools is said to return images")
	}
	// E1 (round 3): a PNG tool the owner refused on this computer cannot return an image (its call is refused), so it does not count.
	stored, err := r.store.RoleTools(ctx, workID, "member")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stored {
		if s.Tool.Name == shot.Name {
			if err := r.store.DecideTool(ctx, owner, s.Digest, false, 1); err != nil {
				t.Fatal(err)
			}
		}
	}
	if open(withTools, lead) {
		t.Fatal("a role whose only image tool the owner refused is said to return images")
	}
	if open(r.skills, lead) {
		t.Fatal("a work core without the tools of the roles says the role returns images")
	}
}
