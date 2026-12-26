package orchestration

import orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"

const (
	// MinTurnOutputBytes is the floor of the bytes a provider CLI process may write to its stdout, and apart to its stderr, in one turn,
	// whatever the task bounds say. Text and stderr never get more.
	MinTurnOutputBytes = 4 << 20
	// ToolImageBudgetBytes is the most image content one attempt's tool server returns to the model, counted as the base64 text
	// of its MCP image blocks (the per-attempt budget of the personal role server and of the Work participant server).
	ToolImageBudgetBytes = 8 << 20
	// ToolImageEchoFactor is how many copies of an admitted image the CLI may write to its own output stream. The pinned Codex
	// writes the full MCP content once, in the item.completed event of the call (item.started carries no result); Claude Code
	// writes it once, in the tool_result of the user line. One more copy is kept as the margin for a newer CLI that repeats the item.
	ToolImageEchoFactor = 2
)

// AdmitsToolImages reports whether a tool server of this turn can return image content to the model: a helper page, a personal role tool that declares
// the PNG result, or a Work attempt the host marked [Turn.WorkToolImages] (the host marks it before the turn's session is decided, and the
// participant server of the attempt drops any image of an attempt it did not mark).
func (t Turn) AdmitsToolImages() bool {
	if t.HelperPages || t.WorkToolImages {
		return true
	}
	if t.PersonalRoleMCPAddress == "" {
		return false
	}
	for _, tool := range t.PersonalRoleTools {
		if tool.ImageOutputVersion == orchv1.PersonalRoleImageOutputVersionPNGBase64V1 {
			return true
		}
	}
	return false
}

// ProcessOutputLimit is the byte limit of the CLI process for ordinary stdout and for stderr: the task bound, never below
// [MinTurnOutputBytes]. Images do not raise it; see [Turn.ImageAllowance].
func (t Turn) ProcessOutputLimit() int {
	return max(t.MaxOutputBytes, MinTurnOutputBytes)
}

// ImageAllowance is the bytes of image echoes the stdout of the CLI of this turn may hold besides ProcessOutputLimit: [ToolImageEchoFactor]
// times the image budget of the tool server, because the CLI echoes each tool result, image bytes included, into the stream the host reads; 0 for a
// turn that admits no image. The one owner of the accounting; the adapters only say which lines are image echoes.
func (t Turn) ImageAllowance() int {
	if !t.AdmitsToolImages() {
		return 0
	}
	return ToolImageEchoFactor * ToolImageBudgetBytes
}

// NoSessionPersistence reports whether the CLI runs without writing its session to disk.
// Both Chat helpers and turns that admit images require a fresh session without native resume.
func (t Turn) NoSessionPersistence() bool {
	return t.Ephemeral || t.AdmitsToolImages()
}
