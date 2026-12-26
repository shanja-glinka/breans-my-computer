package workruntime

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// serviceAnswerFixture is the service part of an assembly answer of a Core that gives the work its cooperator and ambient.
func serviceAnswerFixture() []workbridgev1.ServiceParticipant {
	return []workbridgev1.ServiceParticipant{
		{ParticipantID: work.CooperatorID, Kind: "cooperator", AgentID: "system:cooperator"},
		{ParticipantID: work.AmbientID, Kind: "ambient", AgentID: "system:ambient-work"},
	}
}

// serviceOf lists the service participants of a work in their stored order.
func serviceOf(w work.Work) []work.Participant {
	var out []work.Participant
	for _, p := range w.Participants {
		if p.Kind.Service() {
			out = append(out, p)
		}
	}
	return out
}

// registerService registers the assembly revision under the command, delivers the registration to Core and fails the
// test on a refusal.
func registerService(t *testing.T, uc *RegisterAssembly, r *rig, command, revision string) {
	t.Helper()
	if _, err := uc.Execute(context.Background(), RegisterAssemblyRequest{WorkID: testWorkID, CommandID: command, OwnerID: "owner", Revision: revision}); err != nil {
		t.Fatalf("register %s: %v", revision, err)
	}
	r.confirmRegistrations(t)
}

// TestRegisterAssemblyAddsTheServiceParticipants (10D-2, K97): the service participants of the answer join the team with
// their kind and agent, hold no role, are not the representative, and reach Core with the registration.
func TestRegisterAssemblyAddsTheServiceParticipants(t *testing.T) {
	resp := developmentAssembly()
	resp.Service = serviceAnswerFixture()
	uc, r, _, _, _ := assemblyRig(t, resp)
	registerService(t, uc, r, "register-1", "asm-1")

	w := r.st.states[testWorkID].Work
	svc := serviceOf(w)
	if len(svc) != 2 || len(w.Participants) != 5 {
		t.Fatalf("participants = %+v, want the team of three and two service participants", w.Participants)
	}
	want := []work.Participant{
		{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator},
		{ID: work.AmbientID, AgentID: "system:ambient-work", Kind: work.ParticipantAmbient},
	}
	if !work.ParticipantsEqual(svc, want) {
		t.Errorf("service participants = %+v, want %+v", svc, want)
	}
	for _, p := range svc {
		if len(p.Roles) != 0 || p.DefaultRole != "" || p.ID == w.RepresentativeID {
			t.Errorf("service participant %+v has a role or is the representative", p)
		}
	}
	// The team keeps its place before the service participants and its roles.
	if w.Participants[0].ID != "lead" || w.Participants[1].Roles[0] != "executor" {
		t.Errorf("the team changed: %+v", w.Participants[:3])
	}
	r.confirmRegistrations(t)
	if !slices.Contains(r.registrar.registered, testWorkID) {
		t.Errorf("the registration did not reach Core: %v", r.registrar.registered)
	}
}

// TestRegisterAssemblyWithoutServiceParticipantsIsAsBefore: an answer with none (an old Core, or a work that is not
// cooperating) registers the team alone, and the work has no Coop mark of its own from the registration.
func TestRegisterAssemblyWithoutServiceParticipantsIsAsBefore(t *testing.T) {
	uc, r, _, _, _ := assemblyRig(t, developmentAssembly())
	registerService(t, uc, r, "register-1", "asm-1")
	w := r.st.states[testWorkID].Work
	if len(w.Participants) != 3 || len(serviceOf(w)) != 0 || w.Coop {
		t.Fatalf("work = %+v, want the team alone", w)
	}
}

// TestRegisterAssemblyRefusesAMalformedServiceParticipant: an unknown kind, a kind that disagrees with the id and a
// service participant as the representative are refused before anything is stored.
func TestRegisterAssemblyRefusesAMalformedServiceParticipant(t *testing.T) {
	cases := map[string]func(*workbridgev1.AssemblyResponse){
		"unknown kind": func(a *workbridgev1.AssemblyResponse) {
			a.Service = []workbridgev1.ServiceParticipant{{ParticipantID: work.CooperatorID, Kind: "judge", AgentID: "system:cooperator"}}
		},
		"kind and id disagree": func(a *workbridgev1.AssemblyResponse) {
			a.Service = []workbridgev1.ServiceParticipant{{ParticipantID: work.AmbientID, Kind: "cooperator", AgentID: "system:cooperator"}}
		},
		"no agent": func(a *workbridgev1.AssemblyResponse) {
			a.Service = []workbridgev1.ServiceParticipant{{ParticipantID: work.CooperatorID, Kind: "cooperator"}}
		},
		"service representative": func(a *workbridgev1.AssemblyResponse) {
			a.Service = serviceAnswerFixture()
			a.RepresentativeID = work.CooperatorID
		},
		"listed twice": func(a *workbridgev1.AssemblyResponse) {
			a.Service = append(serviceAnswerFixture(), serviceAnswerFixture()[0])
		},
		"member with a service id": func(a *workbridgev1.AssemblyResponse) {
			a.Participants[1].ParticipantID = work.AmbientID
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			resp := developmentAssembly()
			mutate(&resp)
			uc, r, _, _, _ := assemblyRig(t, resp)
			_, err := uc.Execute(context.Background(), RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-1"})
			if !errors.Is(err, work.ErrInvalid) {
				t.Fatalf("err = %v, want invalid", err)
			}
			if _, stored := r.st.states[testWorkID]; stored {
				t.Error("a refused registration stored the work")
			}
		})
	}
}

// TestReregistrationRepeatsTheFrozenServiceSet (K97): a new revision of a registered work carries exactly the service
// participants it holds, whether the answer repeats them, drops them (an old Core), or names another set.
func TestReregistrationRepeatsTheFrozenServiceSet(t *testing.T) {
	answers := map[string][]workbridgev1.ServiceParticipant{
		"same":         serviceAnswerFixture(),
		"none":         nil,
		"cooperator":   serviceAnswerFixture()[:1],
		"another set":  {{ParticipantID: work.AmbientID, Kind: "ambient", AgentID: "system:ambient-work"}},
		"other agents": {{ParticipantID: work.CooperatorID, Kind: "cooperator", AgentID: "system:other"}, serviceAnswerFixture()[1]},
	}
	for name, service := range answers {
		t.Run(name, func(t *testing.T) {
			first := developmentAssembly()
			first.Service = serviceAnswerFixture()
			uc, r, src, _, _ := assemblyRig(t, first)
			registerService(t, uc, r, "register-1", "asm-1")
			frozen := serviceOf(r.st.states[testWorkID].Work)

			second := secondRevision()
			second.Service = service
			src.mu.Lock()
			src.resp = second
			src.mu.Unlock()
			registerService(t, uc, r, "register-2", "asm-2")

			w := r.st.states[testWorkID].Work
			if w.ConfigRevision != "asm-2" || len(w.Participants) != 6 {
				t.Fatalf("work = %q with %d participants, want the second revision with four members and two service ones", w.ConfigRevision, len(w.Participants))
			}
			if got := serviceOf(w); !work.ParticipantsEqual(got, frozen) {
				t.Errorf("service participants = %+v, want the frozen %+v", got, frozen)
			}
		})
	}
}

// TestReregistrationGivesNoServiceParticipantsToAWorkWithoutThem: a work registered with the team alone is not given
// service participants by a later revision; Core would refuse the composition (K97).
func TestReregistrationGivesNoServiceParticipantsToAWorkWithoutThem(t *testing.T) {
	uc, r, src, _, _ := assemblyRig(t, developmentAssembly())
	registerService(t, uc, r, "register-1", "asm-1")
	second := secondRevision()
	second.Service = serviceAnswerFixture()
	src.mu.Lock()
	src.resp = second
	src.mu.Unlock()
	registerService(t, uc, r, "register-2", "asm-2")
	if w := r.st.states[testWorkID].Work; w.ConfigRevision != "asm-2" || len(serviceOf(w)) != 0 {
		t.Fatalf("work = %q with %+v, want no service participants", w.ConfigRevision, serviceOf(w))
	}
}

// TestReregistrationWithAnOpenCoordinationItemHasNoConflict (K97): the cooperator holds an open item of the work all the
// time, and the service participants are carried into the new configuration, so a re-registration is not a conflict;
// a member with an unfinished item still is.
func TestReregistrationWithAnOpenCoordinationItemHasNoConflict(t *testing.T) {
	first := developmentAssembly()
	first.Service = serviceAnswerFixture()
	uc, r, src, _, _ := assemblyRig(t, first)
	registerService(t, uc, r, "register-1", "asm-1")
	st := r.st.states[testWorkID]
	st.Items = append(st.Items, work.Item{ID: "coordination-1", Kind: work.ItemKindCoordination, AssigneeID: work.CooperatorID, State: work.ItemReady})
	r.st.states[testWorkID] = st

	second := secondRevision()
	second.Service = nil
	src.mu.Lock()
	src.resp = second
	src.mu.Unlock()
	registerService(t, uc, r, "register-2", "asm-2")
	if w := r.st.states[testWorkID].Work; w.ConfigRevision != "asm-2" || len(serviceOf(w)) != 2 {
		t.Fatalf("work = %q with %+v, want the second revision with its service participants", w.ConfigRevision, serviceOf(w))
	}
}

// TestRegisterAssemblyReplayWithServiceParticipantsMovesNothing: the same command again, after the work took a later
// revision, is answered from its receipt.
func TestRegisterAssemblyReplayWithServiceParticipantsMovesNothing(t *testing.T) {
	first := developmentAssembly()
	first.Service = serviceAnswerFixture()
	uc, r, src, _, _ := assemblyRig(t, first)
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-1"}
	if _, err := uc.Execute(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	r.confirmRegistrations(t)
	if res, err := uc.Execute(context.Background(), req); err != nil || !res.Receipt.Replayed {
		t.Fatalf("replay: replayed=%v err=%v", res.Receipt.Replayed, err)
	}
	second := secondRevision()
	src.mu.Lock()
	src.resp = second
	src.mu.Unlock()
	registerService(t, uc, r, "register-2", "asm-2")
	src.mu.Lock()
	src.resp = first
	src.mu.Unlock()
	if res, err := uc.Execute(context.Background(), req); err != nil || !res.Receipt.Replayed {
		t.Fatalf("replay after the second revision: replayed=%v err=%v", res.Receipt.Replayed, err)
	}
}
