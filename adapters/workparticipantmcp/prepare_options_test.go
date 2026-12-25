package workparticipantmcp

import "testing"

// TestPrepareSchemaTakesTheOptionsOfAnAsk: an ask may offer the person answers to pick with a button (D-131), a question without
// them stays valid, and offers that are not a list of {label, value} or exceed the bounds are refused.
func TestPrepareSchemaTakesTheOptionsOfAnAsk(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action string
		ok     bool
	}{
		"no options":    {`{"action":"ask","question":"which?"}`, true},
		"null options":  {`{"action":"ask","question":"which?","options":null}`, true},
		"two options":   {`{"action":"ask","question":"which?","options":[{"label":"A","value":"Use A."},{"label":"B","value":"Use B."}]}`, true},
		"an empty list": {`{"action":"ask","question":"which?","options":[]}`, true},
		"nine options":  {`{"action":"ask","question":"which?","options":[` + nineOptions() + `]}`, false},
		"no value":      {`{"action":"ask","question":"which?","options":[{"label":"A"}]}`, false},
		"empty label":   {`{"action":"ask","question":"which?","options":[{"label":"","value":"x"}]}`, false},
		"extra key":     {`{"action":"ask","question":"which?","options":[{"label":"A","value":"x","hint":"y"}]}`, false},
		"strings":       {`{"action":"ask","question":"which?","options":["A"]}`, false},
	} {
		raw := []byte(`{"request_id":"r1","action":` + c.action + `}`)
		if got := validSchemaArguments(raw, prepareSchema()); got != c.ok {
			t.Errorf("%s: valid = %v, want %v", name, got, c.ok)
		}
	}
}

func nineOptions() string {
	out := ""
	for i := range 9 {
		if i > 0 {
			out += ","
		}
		out += `{"label":"L` + string(rune('a'+i)) + `","value":"v"}`
	}
	return out
}
