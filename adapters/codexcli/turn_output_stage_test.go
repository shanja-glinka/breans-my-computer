package codexcli

import "testing"

func TestCodexFirstOutputRequiresMeaningfulContent(t *testing.T) {
	for _, test := range []struct {
		line           string
		record, output bool
	}{
		{`{"type":"thread.started","thread_id":"thread"}`, true, false},
		{`{"type":"turn.started"}`, true, false},
		{`{"type":"item.completed","item":{"type":"reasoning","text":"private"}}`, true, false},
		{`{"type":"item.completed","item":{"type":"agent_message","text":"answer"}}`, true, true},
		{`{"type":"item.started","item":{"type":"mcp_tool_call"}}`, true, true},
		{`{"type":"item.updated"`, false, false},
	} {
		if record, output := turnOutputClass([]byte(test.line)); record != test.record || output != test.output {
			t.Errorf("%s classified as (%v, %v), want (%v, %v)", test.line, record, output, test.record, test.output)
		}
	}
}
