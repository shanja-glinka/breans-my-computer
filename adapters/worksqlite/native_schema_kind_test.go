package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestOpeningTheBindingTellsTheSchemaTheAttemptWasFrozenWith: the answer to the opening of the binding of a cooperator's attempt names the action schema in
// its snapshot (coop3 only for a work that knows the resource and the journal), so the host offers the actions of the journal to that attempt alone
// (IMPL-071, D-147).
func TestOpeningTheBindingTellsTheSchemaTheAttemptWasFrozenWith(t *testing.T) {
	for name, tc := range map[string]struct {
		flags func(*worksqlite.Store, context.Context) error
		want  string
	}{
		"the resource and the journal": {func(s *worksqlite.Store, ctx context.Context) error {
			if err := s.SetResources(ctx, workID); err != nil {
				return err
			}
			return s.SetDecisions(ctx, workID)
		}, work.SchemaKindCoop3},
		"the resource, the journal and the handoff": {func(s *worksqlite.Store, ctx context.Context) error {
			if err := s.SetResources(ctx, workID); err != nil {
				return err
			}
			if err := s.SetDecisions(ctx, workID); err != nil {
				return err
			}
			return s.SetHandoff(ctx, workID)
		}, work.SchemaKindCoop4},
		"the resource only": {func(s *worksqlite.Store, ctx context.Context) error { return s.SetResources(ctx, workID) }, work.SchemaKindCoop2},
		"neither":           {func(*worksqlite.Store, context.Context) error { return nil }, work.SchemaKindCoop1},
	} {
		t.Run(name, func(t *testing.T) {
			r := &nativeRig{dir: dataDir(t)}
			r.store = openStore(t, r.dir)
			t.Cleanup(func() { closeStore(t, r.store) })
			r.skills = workruntime.NewSkills(r.store).WithClock(testClock())
			w := work.Work{
				ID: workID, OwnerID: "owner", ConfigRevision: "native-config", RepresentativeID: "lead", Coop: true,
				Participants: []work.Participant{{ID: "lead", AgentID: "agent-lead", Roles: []string{"member"}, DefaultRole: "member"}, {ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator}},
				Roles:        []work.RoleSpec{{Key: "member"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 5, ContinuesPerItem: 5},
			}
			r.apply(t, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
				return s.RegisterWork(work.RegisterWorkInput{CommandRef: "native-register", Origin: threadcore.OriginSystem, Work: w})
			})
			ctx := context.Background()
			if err := r.store.SetCoop(ctx, workID); err != nil {
				t.Fatal(err)
			}
			if err := tc.flags(r.store, ctx); err != nil {
				t.Fatal(err)
			}
			r.addTask(t, "coord-1", work.CooperatorID)
			r.start(t, work.CooperatorID, "native-a1", "native-ex1")
			binding := workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: workID, ExecutionRequestID: "native-ex1"}, HostAttemptID: "host-attempt-1", HostFence: "fence-1", HostGeneration: 1}
			opened, err := r.skills.Open(ctx, binding, ports.WorkParticipantSkillsVersionV1, ports.WorkParticipantSkillsV1())
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			if opened.SchemaKind != tc.want {
				t.Fatalf("the opening names the schema %q, want %q", opened.SchemaKind, tc.want)
			}
		})
	}
}
