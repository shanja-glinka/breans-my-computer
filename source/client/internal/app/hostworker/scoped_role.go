package hostworker

import (
	"context"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// ScopedRoleRun supplies the trusted provenance and the authorization boundary of a protected role call.
type ScopedRoleRun struct {
	ActionKey   string
	ObserveOnly bool
}

// ScopedRoleRunner confines a role invocation to the supported Desktop or text tools.
type ScopedRoleRunner interface {
	RunScopedPersonalRole(context.Context, string, orchv1.PersonalRoleTool, map[string]string, ScopedRoleRun) (ports.PersonalRoleToolResult, error)
}

// SkillRoleRunner runs a command a skill gives a helper of a computer task as Work runs a role command (IMPL-085, D-195 item 12): the
// same no-shell runner in the helper's working folder, told the folder with write access and the helper's session area, with no
// desktop scope. Only a command whose grant names its skill and only in a helper that has a working folder reaches it.
type SkillRoleRunner interface {
	RunSkillPersonalRole(ctx context.Context, folder, turnDir string, tool orchv1.PersonalRoleTool, values map[string]string) (ports.PersonalRoleToolResult, error)
}

// SkillCallBinder is implemented beside [SkillRoleRunner]: it binds a command of a skill to what the server froze for its
// helper before the command runs and returns the context of the run, or a refusal that keeps the command from running. Without it
// nothing is bound, and a command that needs such a basis refuses by itself.
type SkillCallBinder interface {
	BindSkillCall(ctx context.Context, command string, parent *orchv1.LoopParent) (context.Context, string)
}

// helperPlace is the working folder of a helper and the session area of its tools.
type helperPlace struct{ Folder, TurnDir string }

type helperPlaceKey struct{}

// withHelperPlace gives the calls of a helper's commands its working folder.
func withHelperPlace(ctx context.Context, place helperPlace) context.Context {
	return context.WithValue(ctx, helperPlaceKey{}, place)
}

// helperPlaceFrom returns the working folder ctx carries; ok is false outside a helper with a folder.
func helperPlaceFrom(ctx context.Context) (helperPlace, bool) {
	place, ok := ctx.Value(helperPlaceKey{}).(helperPlace)
	return place, ok && place.Folder != ""
}
