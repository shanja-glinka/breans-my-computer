package hostworker

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestHostSayToolSchemaCarriesTheSheet(t *testing.T) {
	for _, tool := range loopTools() {
		if tool.Name != loopv1.ToolSay {
			continue
		}
		if !json.Valid(tool.InputSchema) || !strings.Contains(string(tool.InputSchema), `"sheet":{"type":"object"`) {
			t.Fatalf("host say schema has no sheet: %s", tool.InputSchema)
		}
		return
	}
	t.Fatal("the host catalogue has no say tool")
}
