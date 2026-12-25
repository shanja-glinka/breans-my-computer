package workparticipantmcp

import (
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The CLI process limit of a turn with an image-capable tool server is computed from ports.ToolImageBudgetBytes; the budgets the
// servers enforce must stay equal to it, or the limit would not cover the images the host admits.
func TestImageBudgetsMatchTheProcessOutputLimitOwner(t *testing.T) {
	t.Parallel()
	for name, got := range map[string]int{
		"personal role image response":  personalRoleImageResponseBytes,
		"work image response":           maxImageToolResponseBytes,
		"work returned images per turn": maxReturnedImageToolBytes,
	} {
		if got != ports.ToolImageBudgetBytes {
			t.Errorf("%s = %d, want ports.ToolImageBudgetBytes %d", name, got, ports.ToolImageBudgetBytes)
		}
	}
}
