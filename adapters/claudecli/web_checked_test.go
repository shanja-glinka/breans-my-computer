package claudecli

import "testing"

func TestWebCheckedComesFromTheTurn(t *testing.T) {
	t.Parallel()
	for block, want := range map[string]bool{
		`{"type":"tool_use","name":"WebSearch"}`:                                    true,
		`{"type":"server_tool_use","name":"web_fetch"}`:                             true,
		`{"type":"tool_use","name":"WebFetch"}`:                                     true,
		`{"type":"text","text":"WebSearch"}`:                                        false,
		`{"type":"tool_use","name":"StructuredOutput","input":{"webChecked":true}}`: false,
	} {
		line := `{"type":"assistant","message":{"content":[` + block + `]}}`
		result, err := parseTurn([]byte(line+"\n"+`{"type":"result","subtype":"success","result":"{}"}`), nil, false, nil)
		if err != nil || result.WebChecked != want {
			t.Errorf("%s: checked=%v, err=%v", block, result.WebChecked, err)
		}
	}
}
