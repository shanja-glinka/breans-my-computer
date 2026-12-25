package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type participantCaller struct {
	l        *link
	openErr  error
	bindings []ports.WorkParticipantBinding
}

func (c *participantCaller) OpenParticipant(_ context.Context, binding ports.WorkParticipantBinding, version string, names []string) ([]ports.WorkParticipantReceiptNotice, error) {
	c.l.log("participant-open")
	c.bindings = append(c.bindings, binding)
	if version != coreports.WorkParticipantSkillsVersionV1 || !slices.Equal(names, coreports.WorkParticipantSkillsV1()) {
		return nil, errors.New("wrong catalog")
	}
	return []ports.WorkParticipantReceiptNotice{{RequestID: "old#原+1", ReceiptID: "receipt#原+1", Status: "refused", Effect: "none", Code: "unknown_item", Recovery: []string{"Read work_list"}}}, c.openErr
}

func (c *participantCaller) ParticipantCall(_ context.Context, binding ports.WorkParticipantBinding, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	c.l.log("participant-call")
	c.bindings = append(c.bindings, binding)
	return ports.WorkParticipantResponse{RequestID: call.RequestID, ReceiptID: "r", Status: "pending", Effect: "none"}, nil
}

func (c *participantCaller) CloseParticipant(ctx context.Context, binding ports.WorkParticipantBinding) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.l.log("participant-close")
	c.bindings = append(c.bindings, binding)
	return nil
}

func (c *participantCaller) CloseParticipantUnstarted(ctx context.Context, binding ports.WorkParticipantBinding) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.l.log("participant-close-unstarted")
	c.bindings = append(c.bindings, binding)
	return nil
}

type participantFactory struct {
	l        *link
	startErr error
	callback func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error)
}

func (f *participantFactory) Start(_ context.Context, call func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error)) (ports.WorkParticipantToolSession, error) {
	f.l.log("participant-server-open")
	f.callback = call
	if f.startErr != nil {
		return nil, f.startErr
	}
	return participantSession{f.l}, nil
}

type participantSession struct{ l *link }

func (participantSession) Address() string { return "http://127.0.0.1:1234/mcp" }
func (participantSession) Token() string   { return "private-token" }
func (s participantSession) Close() error  { s.l.log("participant-server-close"); return nil }

type participantCLI struct {
	*cli
	factory *participantFactory
	t       *testing.T
}

func (c participantCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "d1", Features: []string{"mcp:per-job"}}, nil
}

func (c participantCLI) ProbeWorkspace(context.Context, string, string, []string) (orch.CanaryReport, error) {
	return orch.CanaryReport{}, nil
}

func (c participantCLI) RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if errors.Is(c.err, ports.ErrNotStarted) {
		// The production adapters can synthesize ErrNotStarted after a CLI exit without a turn-started event.
		c.l.log("spawn")
		return ports.TurnResult{}, c.err
	}
	c.l.log("spawn")
	if ws.Mode != "none" || turn.WorkSkillMCPAddress == "" || turn.WorkSkillMCPToken == "" || !slices.Equal(turn.WorkSkillNames, coreports.WorkParticipantSkillsV1()) {
		c.t.Fatal("native catalog not installed before CLI")
	}
	if !strings.Contains(turn.UserPrompt, "old#原+1") {
		c.t.Fatal("prior receipt recovery notice missing")
	}
	if errors.Is(c.err, ports.ErrCredentialRecovery) {
		// No native tool call was made, but the provider process may still have performed an external action.
		return ports.TurnResult{}, c.err
	}
	if _, err := c.factory.callback(ctx, ports.WorkParticipantCall{RequestID: "action#原+1", Operation: "work_cancel", Args: []byte(`{"request_id":"action#原+1"}`)}); err != nil {
		c.t.Fatal(err)
	}
	return ports.TurnResult{RawText: "Prepared the action; pending completion."}, c.err
}

func TestNativeParticipantLifecycleBindsBeforeCLIAndRevokesEveryExit(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"success", "CLI error", "unknown CLI stop", "open reply lost", "server failed", "CLI exit before turn event"} {
		t.Run(scenario, func(t *testing.T) {
			l := &link{}
			caller, factory := &participantCaller{l: l}, &participantFactory{l: l}
			base := &cli{l: l, digest: "d1"}
			if scenario == "CLI error" {
				base.err = errors.New("provider failed after starting")
			}
			if scenario == "unknown CLI stop" {
				base.err = ports.ErrCredentialRecovery
			}
			if scenario == "CLI exit before turn event" {
				base.err = ports.ErrNotStarted
			}
			if scenario == "open reply lost" {
				caller.openErr = errors.New("reply lost after open")
			}
			if scenario == "server failed" {
				factory.startErr = errors.New("listener unavailable")
			}
			exec := participantCLI{cli: base, factory: factory, t: t}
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
			env.Payload.WorkAttempt = &coreports.WorkAttemptRef{WorkID: "work#原+1", ExecutionRequestID: "request#原+1"}
			env.Payload.WorkSkillNames = coreports.WorkParticipantSkillsV1()
			w.Handle(t.Context(), env)
			calls := kinds(l)
			unstarted := scenario == "open reply lost" || scenario == "server failed"
			closeEvent, forbidden := "participant-close", "participant-close-unstarted"
			if unstarted {
				closeEvent, forbidden = forbidden, closeEvent
			}
			opened, spawn, closed := slices.Index(calls, "participant-open"), slices.Index(calls, "spawn"), slices.Index(calls, closeEvent)
			if opened < 0 || closed <= opened {
				t.Fatalf("open/close lifecycle absent: %v", calls)
			}
			if slices.Contains(calls, forbidden) {
				t.Fatalf("contradictory close dispositions: %v", calls)
			}
			if unstarted {
				if spawn >= 0 {
					t.Fatalf("CLI started after refusal: %v", calls)
				}
			} else if spawn <= opened || spawn >= closed || slices.Index(calls, "participant-server-close") > closed {
				t.Fatalf("wrong lifecycle order: %v", calls)
			}
			for _, binding := range caller.bindings {
				if binding.Ref != *env.Payload.WorkAttempt || binding.HostAttemptID != env.AttemptID || binding.HostFence != "7" || binding.HostGeneration != generation {
					t.Fatalf("binding changed: %+v", binding)
				}
			}
			if scenario == "open reply lost" {
				caller.openErr = nil
				firstBindings := len(caller.bindings)
				retry := env
				retry.AttemptID, retry.Permit.AttemptID, retry.Fence = "a2", "a2", 8
				w.Handle(t.Context(), retry)
				if len(caller.bindings) <= firstBindings || !slices.Contains(kinds(l), "spawn") {
					t.Fatal("lost-Open no-send could not retry with a new attempt in the same generation")
				}
				for _, binding := range caller.bindings[firstBindings:] {
					if binding.HostAttemptID != "a2" || binding.HostFence != "8" || binding.HostGeneration != generation {
						t.Fatalf("retry changed host generation or reused the attempt: %+v", binding)
					}
				}
			}
		})
	}
}

// TestParticipantTurnWithACoreRunApart: a host that supervises no work core (the stand runs workcore as its own process) serves
// the skills through the core's socket, so its Work turns run (IMPL-077: every attempt on the stand failed with
// work_skills_unavailable). A host that supervises its core still refuses while that core is not live, before any open.
func TestParticipantTurnWithACoreRunApart(t *testing.T) {
	t.Parallel()
	for name, core := range map[string]func() hostworker.WorkCoreState{
		"core run apart":       nil,
		"supervised, not live": func() hostworker.WorkCoreState { return hostworker.WorkCoreState{Enabled: true} },
	} {
		t.Run(name, func(t *testing.T) {
			l := &link{}
			caller, factory := &participantCaller{l: l}, &participantFactory{l: l}
			exec := participantCLI{cli: &cli{l: l, digest: "d1"}, factory: factory, t: t}
			w := hostworker.New(l, hostworker.Config{
				HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": exec},
				Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{},
				Now: func() time.Time { return time.Unix(0, generation) }, Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
				WorkCore: core, WorkParticipantCaller: caller, WorkParticipantTools: factory,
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
			calls := kinds(l)
			ran := slices.Contains(calls, "participant-open") && slices.Contains(calls, "spawn")
			if core == nil && !ran {
				t.Fatalf("a turn with the core run apart did not run: %v", calls)
			}
			if core != nil && (slices.Contains(calls, "participant-open") || slices.Contains(calls, "spawn")) {
				t.Fatalf("a supervised core that is not live served a turn: %v", calls)
			}
		})
	}
}
