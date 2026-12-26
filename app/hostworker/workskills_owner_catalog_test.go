package hostworker_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type enabledSkillCatalog struct{}

func (enabledSkillCatalog) SyncSkills(context.Context, skillcatalogv1.ComputerReport) (skillcatalogv1.ComputerSyncResponse, error) {
	return skillcatalogv1.ComputerSyncResponse{Status: skillcatalogv1.SyncApplied, Off: []string{}}, nil
}

// ownerSkillsFactory keeps what the tools of the attempt were started with and lists the skills of the owner when they are served.
type ownerSkillsFactory struct {
	*roleFactory
	roleTool, ownerWords, skills bool
	listed                       ports.WorkParticipantResponse
}

func (f *ownerSkillsFactory) StartWithOptions(ctx context.Context, call func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error), roleTool func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error), opts ports.WorkToolOptions) (ports.WorkParticipantToolSession, error) {
	f.roleTool, f.ownerWords, f.skills = roleTool != nil, opts.OwnerQuestions, opts.OwnerSkills != nil
	if f.skills {
		f.listed = opts.OwnerSkills.OwnerSkills(ctx, ports.WorkOwnerSkillsCall{RequestID: "r1", Action: "list"})
	}
	return f.Start(ctx, call)
}

// TestOwnerSkillsCatalogReachesOnlyItsAttempt runs attempts of every catalog on a computer with a skill: only version 3 has the tool, the
// earlier versions keep exactly their tools, and an attempt without the confirmation that the owner is alone in the Work gets no skill.
func TestOwnerSkillsCatalogReachesOnlyItsAttempt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("---\nname: private-report\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := hostworker.NewLocalSkills(hostworker.LocalSkillsConfig{
		Roots: func() ([]hostworker.LocalSkillRoot, bool) {
			return []hostworker.LocalSkillRoot{{Path: root, Origin: "codex"}}, true
		},
		Sink: enabledSkillCatalog{},
	})
	if err := local.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		names                      []string
		personal                   bool
		roleTool, offered, readsIt bool
	}{
		"version 1":                      {workskillv1.SkillNamesV1(), true, false, false, false},
		"version 2":                      {workskillv1.SkillNamesV2(), true, true, false, false},
		"version 3":                      {workskillv1.SkillNamesV3(), true, true, true, true},
		"version 3 without confirmation": {workskillv1.SkillNamesV3(), false, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var turn ports.Turn
			exec := imageCLI{cli: &cli{l: &link{}, digest: "d1"}, mu: &sync.Mutex{}, turn: &turn}
			caller := &anyCatalogCaller{}
			caller.l = exec.l
			factory := &ownerSkillsFactory{roleFactory: &roleFactory{participantFactory{l: exec.l}}}
			w := hostworker.New(exec.l, hostworker.Config{
				HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": exec},
				Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{},
				Now: func() time.Time { return time.Unix(0, generation) }, Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()}, Personal: true,
				WorkCore:              func() hostworker.WorkCoreState { return hostworker.WorkCoreState{Enabled: true, Live: true} },
				WorkParticipantCaller: caller, WorkParticipantTools: factory,
			}, slog.New(slog.DiscardHandler))
			announces := func() bool {
				return strings.Contains(string(w.Probe(t.Context())[0].Capabilities), workbridgev1.CapabilityWorkOwnerSkillsV1)
			}
			if announces() {
				t.Fatal("a computer without an index of skills announces them")
			}
			w.UseLocalSkills(local)
			if !announces() {
				t.Fatal("a computer with an index of skills does not announce them")
			}
			if err := w.Register(t.Context()); err != nil {
				t.Fatal(err)
			}
			env := workEnvelope(tc.names)
			env.Payload.WorkAttempt.Personal = tc.personal
			// The credential belongs to another person than the requester, so no computer-help server is started for this attempt.
			env.SelectedRoute.CredentialOwnerID = "other"
			env.Authority.AllowedRoutes = []orch.ProviderRoute{*env.SelectedRoute}
			w.Handle(t.Context(), env)
			if turn.WorkSkillMCPAddress == "" || len(turn.WorkSkillNames) != len(tc.names) {
				t.Fatalf("the CLI did not run with the catalog: %v", kinds(exec.l))
			}
			if factory.roleTool != tc.roleTool || factory.ownerWords != tc.roleTool || factory.skills != tc.offered {
				t.Fatalf("work_tool %v, owner questions %v, owner_skills %v", factory.roleTool, factory.ownerWords, factory.skills)
			}
			if strings.Contains(string(factory.listed.Data), "private-report") != tc.readsIt || tc.offered && !tc.readsIt && factory.listed.Code != "skills_unavailable" {
				t.Fatalf("the list of the skills: %+v", factory.listed)
			}
		})
	}
}
