package workruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// ErrToolUnknown reports a fingerprint that names no tool of a work on this computer, or more than one.
var ErrToolUnknown = errors.New("workruntime: no single tool has this fingerprint")

// minDigestPrefix is the shortest prefix of a fingerprint a terminal command accepts.
const minDigestPrefix = 8

// ToolView is a tool of a role of a work as the owner sees it on this computer: the exact command, whether it changes state, and what
// the owner decided.
type ToolView struct {
	WorkID       string
	Role         string
	Name         string
	Purpose      string
	Command      string
	ChangesState bool
	// State is workstate.ToolAllowed or ToolRefused (D-137).
	State  string
	Digest string
}

// ToolAdmin is what the owner does with the tools on this computer: list them and decide on the exact command (IMPL-070 B5a,
// D-129 item 3). It is reached only from the terminal command of the computer; the site has no way to it.
type ToolAdmin struct {
	tools workstate.RoleToolStore
	clock ports.Clock
}

// NewToolAdmin wires the scenario to the tool store and the clock.
func NewToolAdmin(tools workstate.RoleToolStore, clock ports.Clock) *ToolAdmin {
	return &ToolAdmin{tools: tools, clock: clock}
}

// List returns the tools of the works of this computer in the order of work, role and position; a work id narrows it to one work.
func (a *ToolAdmin) List(ctx context.Context, workID string) ([]ToolView, error) {
	stored, err := a.tools.RoleTools(ctx, workID, "")
	if err != nil {
		return nil, err
	}
	out := make([]ToolView, 0, len(stored))
	for _, s := range stored {
		out = append(out, ToolView{WorkID: s.WorkID, Role: s.RoleKey, Name: s.Tool.Name, Purpose: s.Tool.Purpose, Command: s.Tool.Command, ChangesState: s.Tool.ChangesState, State: s.State, Digest: s.Digest})
	}
	return out, nil
}

// Decide records that the owner allowed or refused the tool with the fingerprint (or a prefix of at least eight characters that
// names exactly one). The decision is the owner's of every work that holds a tool with it. It returns the full fingerprint.
func (a *ToolAdmin) Decide(ctx context.Context, digest string, allow bool) (string, error) {
	if len(digest) < minDigestPrefix || strings.ContainsAny(digest, " \t\n") {
		return "", fmt.Errorf("%w: give at least %d characters of the fingerprint", ErrToolUnknown, minDigestPrefix)
	}
	stored, err := a.tools.RoleTools(ctx, "", "")
	if err != nil {
		return "", err
	}
	full := ""
	for _, s := range stored {
		if !strings.HasPrefix(s.Digest, digest) {
			continue
		}
		if full != "" && full != s.Digest {
			return "", fmt.Errorf("%w: the prefix names more than one", ErrToolUnknown)
		}
		full = s.Digest
	}
	if full == "" {
		return "", ErrToolUnknown
	}
	owners, err := a.tools.ToolOwners(ctx, full)
	if err != nil {
		return "", err
	}
	if len(owners) == 0 {
		return "", ErrToolUnknown
	}
	now := a.clock.Now().UnixMilli()
	for _, owner := range owners {
		if err := a.tools.DecideTool(ctx, owner, full, allow, now); err != nil {
			return "", err
		}
	}
	return full, nil
}
