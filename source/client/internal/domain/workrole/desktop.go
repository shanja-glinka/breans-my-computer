package workrole

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// UsesDesktopTool reports explicit desktop use in the accepted command fields of the role and its pinned skills.
// Roles have no separate CV flag. Descriptions, instructions, skill bodies and capability-name guesses are not declarations.
// Invalid persisted command data is an error, never evidence that accessibility alone suffices.
func (r Revision) UsesDesktopTool() (bool, error) {
	uses := false
	for _, tool := range r.EffectiveTools() {
		argv, err := CommandArgv(tool.Command)
		if err != nil {
			return false, err
		}
		uses = uses || clisupport.UsesDesktop(argv)
	}
	return uses, nil
}
