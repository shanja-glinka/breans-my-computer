package hostworker

import (
	"testing"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func TestComputerResumeCannotReopenAPaneFromARetainedInput(t *testing.T) {
	m, rt := consentSessions(t, everyAccess{})
	in := &hostInput{
		Args: ws1.InputArgs{
			Key:            "a1b2c3d4e5f6a7b8",
			ComputerResume: &ws1.ComputerInputResume{PrincipalID: "p", NativeID: "11111111-2222-4333-8444-555555555555", Model: "m"},
		},
		Status: ws1.InputQueued,
	}
	m.restoreComputerInput(t.Context(), in, nil, nil, nil)
	if in.Status != ws1.InputUndelivered || in.Reason != "session_tools_unavailable" || len(rt.started)+len(rt.typed) != 0 {
		t.Fatalf("restored input = %s/%s, started %v, typed %v", in.Status, in.Reason, rt.started, rt.typed)
	}
}
