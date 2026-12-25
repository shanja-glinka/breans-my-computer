package skilllibrary

import (
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
)

// The program name a desktop command was stored with before the product was called Breans, and the name it has now.
const (
	legacyCommandPrefix = "agent-threads "
	breansCommandPrefix = "breans "
)

// RenameCommand returns the command with the current program name when it begins with the previous one, and whether it did.
// The rest of the command stays as it is.
func RenameCommand(command string) (string, bool) {
	rest, ok := strings.CutPrefix(command, legacyCommandPrefix)
	if !ok {
		return command, false
	}
	return breansCommandPrefix + rest, true
}

// PreviousCommand returns the command with the previous program name when it begins with the current one, which is the command a
// tool held before [RenameCommand] changed it, and whether it did begin so. The rest of the command stays as it is.
func PreviousCommand(command string) (string, bool) {
	rest, ok := strings.CutPrefix(command, breansCommandPrefix)
	if !ok {
		return command, false
	}
	return legacyCommandPrefix + rest, true
}

// RenameTools returns a copy of the tools in which every command that begins with the previous program name is renamed, and
// whether any command changed. The tools it is given are not modified.
func RenameTools(tools []workrole.Tool) ([]workrole.Tool, bool) {
	out := slices.Clone(tools)
	changed := false
	for i := range out {
		if command, ok := RenameCommand(out[i].Command); ok {
			out[i].Command = command
			changed = true
		}
	}
	return out, changed
}
