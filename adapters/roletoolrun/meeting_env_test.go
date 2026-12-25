package roletoolrun

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// ownerLinks is a basis as the server freezes it.
var ownerLinks = []meetingv1.Link{{URL: "https://meet.jit.si/a", Message: "m1"}}

// TestAMeetingCommandOfAHelperNeedsTheScopeTheServerConfirmed is IMPL-117 item 5 and the protocol of an older server: without
// the frozen scope the command does not run, whatever the arguments of the call say.
func TestAMeetingCommandOfAHelperNeedsTheScopeTheServerConfirmed(t *testing.T) {
	for name, c := range map[string]struct {
		command, scope string
		refused, bound bool
	}{
		"a server that sends no scope": {"workcore meeting join {link}", "", true, false},
		"the scope of a Work":          {"workcore meeting join {link}", "work:w1", true, false},
		"the confirmed conversation":   {"workcore meeting join {link}", "personal:c1:a1", false, true},
		"another command":              {"workcore doc read {path}", "", false, false},
	} {
		parent := &orchv1.LoopParent{MeetingScope: c.scope, MeetingLinks: meetingv1.EncodeLinks(ownerLinks)}
		ctx, refusal := BindMeetingCall(context.Background(), c.command, parent)
		basis, bound := workruntime.MeetingBasisFrom(ctx)
		if (refusal != "") != c.refused || bound != c.bound {
			t.Errorf("%s: %q %+v", name, refusal, basis)
		}
		if c.refused && !strings.Contains(refusal, "update Breans") {
			t.Errorf("%s: the refusal names no action: %q", name, refusal)
		}
		if c.bound && (basis.Scope != c.scope || !slices.Equal(basis.OwnerLinks, ownerLinks)) {
			t.Errorf("%s: %+v", name, basis)
		}
	}
}

// TestARunCarriesTheMeetingBasisOfItsContextAndNoneWithoutIt is IMPL-117 item 5: the scope and the owner's links come only
// from the confirmed context, and the place of the run set later keeps them.
func TestARunCarriesTheMeetingBasisOfItsContextAndNoneWithoutIt(t *testing.T) {
	has := func(env []string) bool {
		return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, roletoolexec.EnvScope+"=") })
	}
	if has(toolEnv(context.Background())) {
		t.Fatal("a scope without a basis")
	}
	ctx := workruntime.WithMeetingBasis(context.Background(), workruntime.MeetingBasis{
		Scope: "work:w1", OwnerLinks: ownerLinks,
	})
	ctx = workruntime.WithToolPlace(ctx, workruntime.ToolPlace{Folder: "/w", Mode: workbridgev1.WorkspaceWrite})
	env := toolEnv(ctx)
	for _, want := range []string{
		roletoolexec.EnvScope + "=work:w1", roletoolexec.EnvOwnerLinks + `=[{"url":"https://meet.jit.si/a","message":"m1"}]`,
		roletoolexec.EnvWorkFolder + "=/w",
	} {
		if !slices.Contains(env, want) {
			t.Errorf("no %q in %q", want, env)
		}
	}
}
