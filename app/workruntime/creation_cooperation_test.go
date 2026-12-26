package workruntime

import (
	"context"
	"testing"
)

// TestCreationBuildsTheServiceParticipantsOfTheSwitch (10G-S, V3): the creation carries the switch "Cooperation" Core
// froze. On, or from a Core that predates the field, the work is built with the service participants of the assembly
// answer; off, with the team alone, whatever the answer lists, and a redelivery of the attempt builds nothing twice.
func TestCreationBuildsTheServiceParticipantsOfTheSwitch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		noCoop      bool
		wantService int
	}{
		{"switch on or absent", false, 2},
		{"switch off", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := chatAssembly()
			resp.Service = serviceAnswerFixture()
			c := newCreationRig(t, resp)
			cr := creationAttempt(1)
			cr.NoCooperation = tc.noCoop
			if res := c.run(t, cr); res.Outcome != CreationBuilt {
				t.Fatalf("outcome = %v, want built", res.Outcome)
			}
			st, ok := c.st.states[testWorkID]
			if !ok {
				t.Fatal("the work was not built")
			}
			if got := len(serviceOf(st.Work)); got != tc.wantService {
				t.Fatalf("service participants = %d, want %d (%+v)", got, tc.wantService, st.Work.Participants)
			}
			if len(st.Work.Participants) != 1+tc.wantService {
				t.Fatalf("participants = %+v, want the one of the team and %d service", st.Work.Participants, tc.wantService)
			}
			if again := c.run(t, cr); again.Outcome != CreationSkipped {
				t.Fatalf("redelivery = %v, want skipped", again.Outcome)
			}
			c.deliverAll(t)
			if len(c.core.calls) != 1 || len(serviceOf(c.core.calls[0])) != tc.wantService {
				t.Fatalf("registered %d works, service of the first %d", len(c.core.calls), len(serviceOf(c.core.calls[0])))
			}
		})
	}
}

// TestRegisterAssemblyKeepsTheServiceParticipantsOfARegisteredWork: NoService is the switch of a first registration; a work
// that is registered already keeps the service participants it holds when a later revision names it again.
func TestRegisterAssemblyKeepsTheServiceParticipantsOfARegisteredWork(t *testing.T) {
	resp := developmentAssembly()
	resp.Service = serviceAnswerFixture()
	uc, r, _, _, _ := assemblyRig(t, resp)
	registerService(t, uc, r, "register-1", "asm-1")
	if _, err := uc.Execute(context.Background(), RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-2", OwnerID: "owner", Revision: "asm-1", NoService: true}); err != nil {
		t.Fatalf("replay with NoService: %v", err)
	}
	if got := len(serviceOf(r.st.states[testWorkID].Work)); got != 2 {
		t.Fatalf("service participants = %d, want the 2 the work holds", got)
	}
}
