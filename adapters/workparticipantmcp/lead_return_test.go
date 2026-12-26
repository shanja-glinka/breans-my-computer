package workparticipantmcp

import (
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// return_part is offered to the representative of any team and to the cooperator of an engineering Work; an executor, and the cooperator of a
// Work with an earlier instruction, are offered nothing of it.
func TestReturnPartIsInTheSchemaOfWhoMayReturn(t *testing.T) {
	coop := ports.WorkToolOptions{Decisions: true, Handoff: true, OwnerQuestions: true}
	engineer := coop
	engineer.Engineer = true
	for name, tc := range map[string]struct {
		opts                  ports.WorkToolOptions
		plain, grounded, stop bool
	}{
		"the representative":            {ports.WorkToolOptions{OwnerQuestions: true, Lead: true}, true, true, false},
		"an executor":                   {ports.WorkToolOptions{OwnerQuestions: true, Handoff: true}, false, false, false},
		"an executor of an engineer":    {ports.WorkToolOptions{OwnerQuestions: true, Handoff: true, Engineer: true}, false, false, false},
		"the cooperator as before":      {coop, false, false, false},
		"the cooperator as an engineer": {engineer, true, false, true},
	} {
		schema := prepareSchemaOf(tc.opts)
		for raw, want := range map[string]bool{
			`{"request_id":"r","action":{"action":"return_part","itemId":"p","reason":"x"}}`:                                                           tc.plain,
			`{"request_id":"r","action":{"action":"return_part","itemId":"p","reason":"x","criterion":1,"ownerQuote":{"messageId":"m","text":"big"}}}`: tc.grounded,
			`{"request_id":"r","action":{"action":"stop_part","itemId":"p","text":"x"}}`:                                                               tc.stop,
			`{"request_id":"r","action":{"action":"continue","accept":["p"]}}`:                                                                         tc.stop,
		} {
			if got := validSchemaArguments([]byte(raw), schema); got != want {
				t.Errorf("%s: %s is taken: %v, want %v", name, raw, got, want)
			}
		}
	}
}
