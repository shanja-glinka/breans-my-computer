package claudecli

import "testing"

func TestClaudeFirstOutputRequiresMeaningfulContent(t *testing.T) {
	for _, test := range []struct {
		line           string
		record, output bool
	}{
		{`{"type":"system","subtype":"init"}`, true, false},
		{`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"private"}]}}`, true, false},
		{`{"type":"assistant","message":{"content":[{"type":"text","text":"answer"}]}}`, true, true},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call"}]}}`, true, true},
		{`{"type":"result","is_error":true,"result":"login required"}`, true, false},
		{`{"type":"assistant"`, false, false},
	} {
		if record, output := turnOutputClass([]byte(test.line)); record != test.record || output != test.output {
			t.Errorf("%s classified as (%v, %v), want (%v, %v)", test.line, record, output, test.record, test.output)
		}
	}
}
