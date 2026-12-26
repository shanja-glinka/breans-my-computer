package workruntime

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// RoleToolNotes writes, for the attempts a schedule starts, what each role of a work may call (IMPL-070, D-129): the
// tools written for the role and whether the owner allowed each on this computer. The text is information for the agent;
// the allowance itself is checked again at every call (RoleToolCalls).
type RoleToolNotes struct {
	tools workstate.RoleToolStore
}

// NewRoleToolNotes wires the reader to the store of the tools.
func NewRoleToolNotes(tools workstate.RoleToolStore) *RoleToolNotes {
	return &RoleToolNotes{tools: tools}
}

// roleToolReader reads the notes about the tools of the roles of a work.
type roleToolReader interface {
	// RoleToolNotes returns one note for every role of the work that has tools; a role without tools has none.
	RoleToolNotes(ctx context.Context, st work.State) []work.RoleToolsNote
}

// RoleToolNotes returns the notes of the roles the participants of the work hold. A role whose tools cannot be read gets
// no note: the agent then learns of a tool only when it calls it, and nothing is shown that the store did not confirm.
func (r *RoleToolNotes) RoleToolNotes(ctx context.Context, st work.State) []work.RoleToolsNote {
	if r == nil || r.tools == nil {
		return nil
	}
	var roles []string
	for _, p := range st.Work.Participants {
		for _, role := range p.Roles {
			if !slices.Contains(roles, role) {
				roles = append(roles, role)
			}
		}
	}
	var out []work.RoleToolsNote
	for _, role := range roles {
		tools, err := r.tools.RoleTools(ctx, st.Work.ID, role)
		if err != nil || len(tools) == 0 {
			continue
		}
		out = append(out, work.RoleToolsNote{Role: role, Text: roleToolsText(tools)})
	}
	return out
}

// roleToolsText is the note of one role: for each tool its name, what it does, when to reach for it, its arguments and
// the state of the owner's allowance.
func roleToolsText(tools []workstate.StoredTool) string {
	var b strings.Builder
	for i, t := range tools {
		if i > 0 {
			b.WriteString("\n")
		}
		state := "refused by the owner: it does not run"
		if t.State == workstate.ToolAllowed {
			state = "allowed"
			if t.Foreign == nil {
				state = "permission checked before use"
			} else if *t.Foreign {
				state = "another person wrote it; it runs only after the owner turns it on; continue without it if it is refused"
			}
		}
		kind := "reads only"
		if t.Tool.ChangesState {
			kind = "changes state"
		}
		fmt.Fprintf(&b, "- %s (%s; %s)\n  What it does: %s\n  When to use: %s\n", t.Tool.Name, kind, state, t.Tool.Purpose, t.Tool.WhenToUse)
		if t.Tool.ChecksResult {
			if t.Foreign != nil && !*t.Foreign {
				b.WriteString("  A check of your result: the computer runs it itself when you hand in. While it fails, the result comes back to you with its output instead of going on, so run it yourself and make it pass before you hand in.\n")
			} else {
				b.WriteString("  A check of your result: if permitted, the computer runs it when you hand in. A failed check can return the result to you with its output.\n")
			}
		}
		if t.Tool.ChecksBatch {
			b.WriteString("  A check of the whole batch: the computer runs it itself once, on the fixed version of the tree, when every part delegated in one step is handed in and through its own checks and reviews. Its outcome reaches the cooperator; a failure does not make the batch ready for acceptance.\n")
		}
		if len(t.Tool.Arguments) == 0 {
			b.WriteString("  Arguments: none\n")
			continue
		}
		b.WriteString("  Arguments:\n")
		for _, a := range t.Tool.Arguments {
			need := "optional"
			if a.Required {
				need = "required"
			}
			fmt.Fprintf(&b, "  - %s (%s): %s\n", a.Name, need, a.Description)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
