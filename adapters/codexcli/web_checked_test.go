package codexcli

import "testing"

func TestWebCheckedComesFromTheTurn(t *testing.T) {
	t.Parallel()
	for item, want := range map[string]bool{
		`{"type":"item.completed","item":{"type":"web_search","action":{"type":"search"}}}`:    true,
		`{"type":"item.completed","item":{"type":"web_search","action":{"type":"open_page"}}}`: true,
		`{"type":"item.started","item":{"type":"web_search"}}`:                                 false,
		`{"type":"item.completed","item":{"type":"agent_message","text":"web_search"}}`:        false,
	} {
		result, err := parseTurn([]byte(item+"\n"+`{"type":"turn.completed"}`), nil, false, nil)
		if err != nil || result.WebChecked != want {
			t.Errorf("%s: checked=%v, err=%v", item, result.WebChecked, err)
		}
	}
}
