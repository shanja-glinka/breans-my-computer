package workparticipantmcp

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestPrepareSchemaTakesUnderstandingAndAudience(t *testing.T) {
	for name, tc := range map[string]struct {
		action string
		valid  bool
	}{
		"understanding":      {`{"action":"delegate","understanding":{"summary":"Horario actualizado","doneWhen":["La hora es correcta"],"decided":null}}`, true},
		"null understanding": {`{"action":"delegate","understanding":null}`, true},
		"missing condition":  {`{"action":"delegate","understanding":{"summary":"A short note"}}`, false},
		"empty conditions":   {`{"action":"delegate","understanding":{"summary":"A short note","doneWhen":[]}}`, false},
		"summary at limit":   {`{"action":"delegate","understanding":{"summary":"` + strings.Repeat("é", work.MaxUnderstandingSummaryRunes) + `","doneWhen":["Done"]}}`, true},
		"summary too long":   {`{"action":"delegate","understanding":{"summary":"` + strings.Repeat("é", work.MaxUnderstandingSummaryRunes+1) + `","doneWhen":["Done"]}}`, false},
		"extra property":     {`{"action":"delegate","understanding":{"summary":"A short note","doneWhen":["Done"],"extra":true}}`, false},
		"owner audience":     {`{"action":"submit","audience":"owner"}`, true},
		"team audience":      {`{"action":"submit","audience":"team"}`, true},
		"unknown audience":   {`{"action":"submit","audience":"all"}`, false},
		"null audience":      {`{"action":"submit","audience":null}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			raw := []byte(`{"request_id":"prepare","action":` + tc.action + "}")
			if got := validSchemaArguments(raw, prepareSchema()); got != tc.valid {
				t.Fatalf("valid = %t, want %t", got, tc.valid)
			}
		})
	}
}
