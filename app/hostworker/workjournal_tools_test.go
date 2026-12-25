package hostworker_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// schemaCaller is a caller of the work core that tells the action schema the attempt was frozen with when it opens the binding.
type schemaCaller struct {
	*participantCaller
	kind string
}

func (c schemaCaller) OpenParticipantSchema(ctx context.Context, binding ports.WorkParticipantBinding, version string, names []string) (ports.WorkParticipantOpened, error) {
	notices, err := c.OpenParticipant(ctx, binding, version, names)
	return ports.WorkParticipantOpened{Notices: notices, SchemaKind: c.kind}, err
}

// optionsFactory is a factory of the tools that takes the options of an attempt and records them.
type optionsFactory struct {
	*participantFactory
	started []ports.WorkToolOptions
}

func (f *optionsFactory) StartWithOptions(_ context.Context, call func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error), _ func(context.Context, ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error), opts ports.WorkToolOptions) (ports.WorkParticipantToolSession, error) {
	f.started = append(f.started, opts)
	return f.Start(context.Background(), call)
}

// TestTheJournalIsOfferedToAnAttemptFrozenWithCoop3Only: the host starts the tools of an attempt with the actions of the journal of decisions only when the
// work core told that the attempt was frozen with the schema coop3; any other schema, and a core that tells none, starts the tools as before the journal.
func TestTheJournalIsOfferedToAnAttemptFrozenWithCoop3Only(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		kind    string
		options bool
		want    ports.WorkToolOptions
	}{
		"coop3":                  {workbridgev1.SchemaCoop3, true, ports.WorkToolOptions{Decisions: true}},
		"coop2":                  {workbridgev1.SchemaCoop2, false, ports.WorkToolOptions{}},
		"coop1":                  {workbridgev1.SchemaCoop1, false, ports.WorkToolOptions{}},
		"v2":                     {workbridgev1.SchemaV2, false, ports.WorkToolOptions{}},
		"a core that tells none": {"", false, ports.WorkToolOptions{}},
	} {
		t.Run(name, func(t *testing.T) {
			l := &link{}
			caller := schemaCaller{participantCaller: &participantCaller{l: l}, kind: tc.kind}
			plain := &participantFactory{l: l}
			factory := &optionsFactory{participantFactory: plain}
			exec := participantCLI{cli: &cli{l: l, digest: "d1"}, factory: plain, t: t}
			w := hostworker.New(l, hostworker.Config{
				HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": exec},
				Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{},
				Now: func() time.Time { return time.Unix(0, generation) }, Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
				WorkCore:              func() hostworker.WorkCoreState { return hostworker.WorkCoreState{Enabled: true, Live: true} },
				WorkParticipantCaller: caller, WorkParticipantTools: factory,
			}, slog.New(slog.DiscardHandler))
			w.Probe(t.Context())
			if err := w.Register(t.Context()); err != nil {
				t.Fatal(err)
			}
			env := envelope()
			env.Authority.Origin, env.Authority.PersonalHostID, env.Authority.PersonalWorkerGeneration = orch.OriginCoreWork.Scope(), "h", 1
			env.Authority.WorkspaceMode = "none"
			env.Authority.RequesterID, env.Authority.BudgetOwnerID = "owner", "owner"
			env.Payload.WorkAttempt = &coreports.WorkAttemptRef{WorkID: "work-1", ExecutionRequestID: "request-1"}
			env.Payload.WorkSkillNames = coreports.WorkParticipantSkillsV1()
			w.Handle(t.Context(), env)
			if tc.options {
				if len(factory.started) != 1 || factory.started[0] != tc.want {
					t.Fatalf("started with %+v, want one start with %+v", factory.started, tc.want)
				}
				return
			}
			if len(factory.started) != 0 {
				t.Fatalf("an attempt of the schema %q was started with the options %+v", tc.kind, factory.started)
			}
			if !slices.Contains(kinds(l), "participant-server-open") {
				t.Fatalf("the tools were not started the plain way: %v", kinds(l))
			}
		})
	}
}
