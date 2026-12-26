package worksqlite_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/projectkit"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type trialAssembly struct{}

func (trialAssembly) Assembly(_ context.Context, _, revision string) (workbridgev1.AssemblyResponse, error) {
	return workbridgev1.AssemblyResponse{
		Header: wire.V1(), Revision: revision, RepresentativeID: "lead",
		Participants: []workbridgev1.AssemblyParticipant{{ParticipantID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"}},
		Roles:        []workbridgev1.AssemblyRole{{Key: "coordinator", Workspace: workbridgev1.WorkspaceWrite, Duty: true}},
	}, nil
}

type trialDecision struct {
	id       string
	ref      workbridgev1.TrialRef
	decision string
}

func (d *trialDecision) TrialDecision(_ context.Context, id string, ref workbridgev1.TrialRef) (string, error) {
	if id != d.id || ref != d.ref {
		return "", errors.New("wrong trial")
	}
	return d.decision, nil
}

func TestTeamTrialSurvivesRestartAndReleasesOnlyItsCopy(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{workbridgev1.TrialKept, workbridgev1.TrialRetired} {
		t.Run(decision, func(t *testing.T) {
			ctx, dir := t.Context(), dataDir(t)
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(home, "shop")
			if err := os.Mkdir(repo, 0o700); err != nil {
				t.Fatal(err)
			}
			git := gitbox.New([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0"})
			if err := git.InitProject(ctx, repo); err != nil {
				t.Fatal(err)
			}
			unsaved := filepath.Join(repo, "notes.txt")
			if err := os.WriteFile(unsaved, []byte("mine"), 0o600); err != nil {
				t.Fatal(err)
			}
			const id = "44444444-4444-4444-8444-444444444444"
			wish := workbridgev1.ProjectFolder{TrialOf: "11111111-1111-4111-8111-111111111111", TrialDraft: "22222222-2222-4222-8222-222222222222", TrialSource: "33333333-3333-4333-8333-333333333333", TrialAttempt: 2}
			policy := workruntime.FolderPolicy{Home: home, UID: os.Getuid()}
			log := slog.New(slog.DiscardHandler)
			creator := func(store *worksqlite.Store) *workruntime.CreateFromRevision {
				projects := workruntime.NewProjectFolders(store, store, store, policy, git, &projectChoiceLink{}, log).WithProjectChoices(store)
				reg := workruntime.NewRegisterAssembly(trialAssembly{}, workruntime.NewRegisterWork(store), store, store, policy)
				return workruntime.NewCreateFromRevision(trialAssembly{}, reg, store, nil).WithProjectFolders(projects)
			}
			store := openStore(t, dir)
			if err := store.SaveProjectChoice(ctx, wish.TrialOf, repo); err != nil {
				t.Fatal(err)
			}
			create := creator(store)
			plan, err := create.Prepare(ctx, id, "owner", "revision", ports.HostCapabilities{}, wish, false)
			if err != nil || plan.Workspace != workruntime.PlanBox(repo, id).Path {
				t.Fatalf("plan %+v: %v", plan, err)
			}
			if _, err := os.Stat(filepath.Join(plan.Workspace, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private edit copied: %v", err)
			}
			if err := create.Build(ctx, plan); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(plan.Workspace, "answer.txt"), []byte("trial"), 0o600); err != nil {
				t.Fatal(err)
			}
			boxes := workruntime.NewBoxResources(store, git, idgen.NewRandom(), testClock(), log)
			if err := boxes.EnsureRecorded(ctx, id); err != nil {
				t.Fatal(err)
			}
			kit := projectkit.New([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, projectkit.Tools{Git: func(ctx context.Context, _ string, folder string, args ...string) (string, error) {
				return git.InCopy(ctx, folder, args...)
			}})
			accepted := kit.Tree(ctx, plan.Workspace)
			if len(accepted) != 64 {
				t.Fatalf("missing project tree: %q", accepted)
			}
			_, _, err = store.Apply(ctx, id, "submitted", "fp", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
				s.Items = []work.Item{{WorkID: id, ID: "root", AssigneeID: "lead", SourceMessageID: "request", State: work.ItemSubmitted}}
				ev := work.Event{Seq: s.NextSeq, Kind: work.EventResourceReverted, CommandRef: "done", Origin: threadcore.OriginSystem}
				s.NextSeq++
				return s, []work.Event{ev}, nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			cmd := workruntime.NewCommand(store).WithTrialTrees(&projectjobs.Service{Tree: kit.Tree})
			out, err := cmd.Execute(ctx, workruntime.CommandRequest{WorkID: id, CommandID: "accept", Actor: "owner", Origin: threadcore.OriginHuman, Op: work.AcceptResultInput{ItemID: "root"}})
			if err != nil || out.State.Trial.AcceptedTree != accepted {
				t.Fatalf("accept: %+v %v", out.State.Trial, err)
			}
			before := out.State
			closeStore(t, store)
			store = openStore(t, dir)
			defer closeStore(t, store)
			create = creator(store)
			if err := create.Build(ctx, plan); err != nil {
				t.Fatal(err)
			}
			wrong := plan
			wrong.Trial.TrialAttempt++
			if err := create.Build(ctx, wrong); err == nil {
				t.Fatal("the work was reused for a different attempt")
			}
			s, err := store.Load(ctx, id)
			want := work.TeamTrial{TrialOf: wish.TrialOf, TrialDraft: wish.TrialDraft, TrialSource: wish.TrialSource, TrialAttempt: wish.TrialAttempt, AcceptedTree: accepted}
			if err != nil || s.Trial != want || s.NextSeq != before.NextSeq || !s.TrialDone() {
				t.Fatalf("replayed trial %+v: %v", s.Trial, err)
			}
			boxes = workruntime.NewBoxResources(store, git, idgen.NewRandom(), testClock(), log)
			reader := &trialDecision{id: id, ref: workbridgev1.TrialRef{Draft: wish.TrialDraft, Source: wish.TrialSource, Attempt: wish.TrialAttempt}}
			results := workruntime.NewWorkResults(boxes, git, nil, nil, log).WithTrialDecisions(reader)
			if word, _, err := results.Apply(ctx, id, "stale"); err != nil || word != work.ReleaseBlocked {
				t.Fatalf("premature transfer: %s %v", word, err)
			}
			if err := results.Refresh(ctx, true); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(plan.Workspace, "answer.txt")); err != nil || string(b) != "trial" {
				t.Fatalf("lost trial: %v", err)
			}
			reader.decision = decision
			if err := results.Refresh(ctx, true); err != nil {
				t.Fatal(err)
			}
			if s, err := store.Load(ctx, id); err != nil || s.Resource == nil || s.Resource.State != work.ResourceReleased || s.Trial != want {
				t.Fatalf("release: %+v, %v", s.Resource, err)
			}
			if _, err := os.Stat(plan.Workspace); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("trial worktree retained: %v", err)
			}
			if b, err := os.ReadFile(unsaved); err != nil || string(b) != "mine" {
				t.Fatalf("lost owner's changes: %v", err)
			}
			if _, err := os.Stat(filepath.Join(repo, "answer.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("automatic transfer")
			}
			if decision == workbridgev1.TrialRetired {
				if word, _, err := results.Apply(ctx, id, "stale"); err != nil || word != work.ReleaseBlocked {
					t.Fatalf("retired transfer: %s %v", word, err)
				}
			}
		})
	}
}
