package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestOwnerProgressStartIsPublishedOncePerAssignment(t *testing.T) {
	first := work.Attempt{ItemID: "assignment", ExecutionRequestID: "first"}
	retry := work.Attempt{ItemID: first.ItemID, ExecutionRequestID: "retry"}
	separate := work.Attempt{ItemID: "separate", ExecutionRequestID: "separate-attempt"}
	state := work.State{Attempts: []work.Attempt{first, retry, separate}}

	migrated := workids.Derived(work.OwnerProgressIDPrefix, first.ExecutionRequestID+":start")
	stable, found := ownerProgressMessageID(state, first, "start")
	if found || stable == migrated {
		t.Fatal("a new start must be identified by the assignment")
	}
	for _, priorID := range []string{migrated, stable} {
		state.PeerMessages = []work.PeerMessage{{ID: priorID, ItemID: first.ItemID}}
		if got, found := ownerProgressMessageID(state, retry, "start"); !found || got != priorID {
			t.Fatalf("the continued assignment would publish a duplicate start: %q, %t", got, found)
		}
		if _, found := ownerProgressMessageID(state, separate, "start"); found {
			t.Fatal("an independent assignment lost its own start")
		}
		if _, found := ownerProgressMessageID(state, retry, "update"); found {
			t.Fatal("the previous start suppressed a real update")
		}
	}
}

func TestOwnerProgressStartRequiresASoleTeamMember(t *testing.T) {
	for _, tt := range []struct {
		name        string
		team        bool
		phase       string
		wantRefusal bool
	}{
		{name: "start with service participants", phase: "start"},
		{name: "team start", team: true, phase: "start", wantRefusal: true},
		{name: "team update in private Work", team: true, phase: "update"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			binding := workskillv1.Binding{
				Ref:           workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"},
				HostAttemptID: "host-attempt", HostFence: "fence", HostGeneration: 1,
			}
			state := telegramWriteState()
			state.Work.RepresentativeID, state.Work.ConfigRevision = "agent", "v1"
			state.Work.Participants = []work.Participant{
				{ID: "agent"}, {ID: work.CooperatorID, Kind: work.ParticipantCooperator}, {ID: work.AmbientID, Kind: work.ParticipantAmbient},
			}
			if tt.team {
				state.Work.Participants = append(state.Work.Participants, work.Participant{ID: "other", Kind: work.ParticipantMember})
			}
			state.Items[0].State, state.Items[0].Generation, state.Items[0].AssigneeID = work.ItemRunning, 1, "agent"
			state.Attempts = []work.Attempt{{
				ItemID: state.Items[0].ID, ExecutionRequestID: binding.Ref.ExecutionRequestID, ParticipantID: "agent", Generation: 1,
				Snapshot: work.Snapshot{Schema: true, ConfigRevision: "v1"},
			}}
			store := &workImageStore{state: state, session: workstate.SkillSession{Data: mustJSON(skillMetadata{Native: true, Binding: binding})}}
			uc := NewRoleToolCalls(store, store, nil, imageToolUnusedExecutor{}, fixedClock{}, "").WithWorkAudience(telegramWriteAudience{personal: true})
			reply, err := uc.Call(t.Context(), binding, workskillv1.ToolCall{
				Name: workskillv1.ReportProgressTool, Arguments: map[string]string{"phase": tt.phase, "text": "The original request is open."},
			})
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantRefusal {
				if reply.Code != workskillv1.CodeToolRefused || reply.Effect != workskillv1.EffectNone || len(store.state.PeerMessages) != 0 {
					t.Fatalf("team start was not refused: %+v", reply)
				}
			} else if reply.Status != workskillv1.StatusApplied || len(store.state.PeerMessages) != 1 {
				t.Fatalf("private progress did not reach the owner: %+v", reply)
			}
		})
	}
}
