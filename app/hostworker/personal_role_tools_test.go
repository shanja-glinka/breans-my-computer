package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

type personalRoleLinkStub struct {
	allowed    bool
	reason     string
	ownerWords string
	err        error
	calls      int
}

type personalRoleHostLinkStub struct {
	ports.HostLink
	*personalRoleLinkStub
}

func (s *personalRoleHostLinkStub) PersonalRoleTool(ctx context.Context, attemptID string, fence int64, name string, args map[string]string) (allowed bool, reason, ownerWords string, err error) {
	return s.personalRoleLinkStub.PersonalRoleTool(ctx, attemptID, fence, name, args)
}

func (s *personalRoleLinkStub) PersonalRoleTool(context.Context, string, int64, string, map[string]string) (allowed bool, reason, ownerWords string, err error) {
	s.calls++
	return s.allowed, s.reason, s.ownerWords, s.err
}

type personalRoleRunnerStub struct {
	calls           int
	decisionRefused bool
	decisionErr     error
	beginErr        error
	finishErr       error
	policyOwner     string
	fingerprint     string
	finishOutcome   []string
	nextAuditID     int
}

func (s *personalRoleRunnerStub) RunPersonalRole(context.Context, string, orchv1.PersonalRoleTool, map[string]string) (ports.PersonalRoleToolResult, error) {
	s.calls++
	return ports.PersonalRoleToolResult{Output: "ran"}, nil
}

type imagePersonalRoleRunnerStub struct{ *personalRoleRunnerStub }

func (s *imagePersonalRoleRunnerStub) RunPersonalRoleImage(context.Context, string, orchv1.PersonalRoleTool, map[string]string) (ports.PersonalRoleToolResult, error) {
	s.calls++
	return ports.PersonalRoleToolResult{ImageMIMEType: "image/png", ImageData: []byte("synthetic")}, nil
}

func (s *personalRoleRunnerStub) PersonalRoleToolAllowed(_ context.Context, owner, fingerprint string) (bool, error) {
	s.policyOwner, s.fingerprint = owner, fingerprint
	if s.decisionErr != nil {
		return false, s.decisionErr
	}
	return !s.decisionRefused, nil
}

func (s *personalRoleRunnerStub) PersonalRoleToolFingerprint(tool orchv1.PersonalRoleTool) (string, error) {
	canonical := workrole.Tool{Name: tool.Name, Command: tool.Command, ChangesState: tool.ChangesState, Arguments: make([]workrole.ToolArgument, 0, len(tool.Arguments))}
	for _, argument := range tool.Arguments {
		canonical.Arguments = append(canonical.Arguments, workrole.ToolArgument{Name: argument.Name, Required: argument.Required})
	}
	return canonical.Fingerprint(), nil
}

func (s *personalRoleRunnerStub) BeginPersonalRoleTool(_ context.Context, attempt string, _ int64, owner, _, _, fingerprint string) (ports.PersonalRoleCallAudit, error) {
	if s.beginErr != nil {
		return ports.PersonalRoleCallAudit{}, s.beginErr
	}
	s.nextAuditID++
	s.policyOwner, s.fingerprint = owner, fingerprint
	return ports.PersonalRoleCallAudit{ID: attempt + "-audit", Sequence: int64(s.nextAuditID)}, nil
}

func (s *personalRoleRunnerStub) FinishPersonalRoleTool(_ context.Context, _ string, _ int64, _, outcome string) error {
	s.finishOutcome = append(s.finishOutcome, outcome)
	return s.finishErr
}

type personalRoleFactoryStub struct{}

func (personalRoleFactoryStub) StartPersonalRole(context.Context, []orchv1.PersonalRoleTool, func(context.Context, ports.PersonalRoleToolCall) (ports.PersonalRoleToolResult, error)) (ports.ToolSession, error) {
	return nil, nil
}

func personalRoleEnvelope() ports.Envelope {
	return ports.Envelope{AttemptID: "attempt-1", Fence: 5, Authority: &orch.ProviderAuthority{
		Origin: orch.OriginMessengerTask.Scope(), RequesterID: "owner", BudgetOwnerID: "owner", PersonalHostID: "owner-host", PersonalWorkerGeneration: 1,
	}, SelectedRoute: &orch.ProviderRoute{ConnectionID: "personal:owner-host"}, Payload: ports.Payload{PersonalRole: &orchv1.PersonalRoleGrant{
		Version: orchv1.PersonalRoleGrantVersion, BindingGeneration: 2, RoleRevisionID: "role-rev", RoleDigest: "role-digest",
		Tools: []orchv1.PersonalRoleTool{{Name: "echo_text", Purpose: "Print text.", WhenToUse: "When needed.", Command: "printf {text}", Arguments: []orchv1.PersonalRoleToolArgument{{Name: "text", Required: true}}}},
	}}}
}

func personalRoleTestWorker(runner *personalRoleRunnerStub) *Worker {
	return &Worker{cfg: Config{HostID: "owner-host", PersonalRoleRunner: runner}}
}

func TestPersonalRoleToolRunsOnlyAfterFreshAuthorization(t *testing.T) {
	env := personalRoleEnvelope()
	call := ports.PersonalRoleToolCall{ToolName: "echo_text", Arguments: map[string]string{"text": "hello"}}

	t.Run("authorized call reaches the injected runner", func(t *testing.T) {
		link := &personalRoleLinkStub{allowed: true}
		runner := &personalRoleRunnerStub{}
		w := personalRoleTestWorker(runner)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
		canonical := workrole.Tool{Name: "echo_text", Command: "printf {text}", Arguments: []workrole.ToolArgument{{Name: "text", Required: true}}}
		if err != nil || !result.Allowed || runner.calls != 1 || link.calls != 1 || runner.policyOwner != "owner" || runner.fingerprint != canonical.Fingerprint() ||
			len(runner.finishOutcome) != 1 || runner.finishOutcome[0] != ports.PersonalRoleToolOutcomeSucceeded {
			t.Fatalf("call = %+v, %v; authorization calls %d, runner calls %d", result, err, link.calls, runner.calls)
		}
	})

	t.Run("revoked permission never reaches command runner", func(t *testing.T) {
		link := &personalRoleLinkStub{reason: "role_revoked"}
		runner := &personalRoleRunnerStub{}
		w := personalRoleTestWorker(runner)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
		if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 || runner.calls != 0 {
			t.Fatalf("call = %+v, %v; authorization calls %d, runner calls %d", result, err, link.calls, runner.calls)
		}
	})

	t.Run("unreachable authority never reaches command runner", func(t *testing.T) {
		link := &personalRoleLinkStub{err: wire.NewError(wire.CodeStaleFence, "refused argument: hello")}
		runner := &personalRoleRunnerStub{}
		w := personalRoleTestWorker(runner)
		var log bytes.Buffer
		w.log = slog.New(slog.NewJSONHandler(&log, nil))
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
		if err != nil || result.Allowed || result.Code != "role_authority_unavailable" || runner.calls != 0 {
			t.Fatalf("call = %+v, %v; runner calls %d", result, err, runner.calls)
		}
		var record map[string]any
		if json.Unmarshal(log.Bytes(), &record) != nil || record["attempt"] != env.AttemptID || record["reason"] != "stale_fence" || strings.Contains(log.String(), "hello") {
			t.Fatalf("missing or unsafe authority diagnostic: %s", log.String())
		}
	})

	for _, refusal := range []string{"stale_fence", "task_cancelled"} {
		t.Run(refusal+" never reaches command runner", func(t *testing.T) {
			link := &personalRoleLinkStub{reason: refusal}
			runner := &personalRoleRunnerStub{}
			w := personalRoleTestWorker(runner)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
			if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 || runner.calls != 0 {
				t.Fatalf("call = %+v, %v; authorization calls %d, runner calls %d", result, err, link.calls, runner.calls)
			}
		})
	}

	t.Run("local owner refusal is audited without starting the child", func(t *testing.T) {
		link := &personalRoleLinkStub{allowed: true}
		runner := &personalRoleRunnerStub{decisionRefused: true}
		w := personalRoleTestWorker(runner)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
		if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 || runner.calls != 0 ||
			runner.policyOwner != "owner" || len(runner.finishOutcome) != 1 || runner.finishOutcome[0] != ports.PersonalRoleToolOutcomeRefused {
			t.Fatalf("locally refused call = %+v, %v; runner=%+v", result, err, runner)
		}
	})

	t.Run("local policy read failure fails closed", func(t *testing.T) {
		link := &personalRoleLinkStub{allowed: true}
		runner := &personalRoleRunnerStub{decisionErr: errors.New("work.db unavailable")}
		w := personalRoleTestWorker(runner)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
		if err != nil || result.Allowed || result.Code != "tool_refused" || runner.calls != 0 || len(runner.finishOutcome) != 1 ||
			runner.finishOutcome[0] != ports.PersonalRoleToolOutcomePolicyUnavailable {
			t.Fatalf("policy read failure = %+v, %v; runner=%+v", result, err, runner)
		}
	})

	t.Run("audit intent failure fails closed before policy or child", func(t *testing.T) {
		link := &personalRoleLinkStub{allowed: true}
		runner := &personalRoleRunnerStub{beginErr: errors.New("audit unavailable")}
		w := personalRoleTestWorker(runner)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, env, t.TempDir(), call)
		if err != nil || result.Allowed || result.Code != "tool_refused" || runner.calls != 0 || runner.fingerprint != "" {
			t.Fatalf("audit failure = %+v, %v; runner=%+v", result, err, runner)
		}
	})

	t.Run("revoked permission never reaches the runner", func(t *testing.T) {
		deniedEnv := personalRoleEnvelope()
		deniedEnv.Payload.PersonalRole.Tools[0] = orchv1.PersonalRoleTool{
			Name: "write_marker", Purpose: "Write a marker.", WhenToUse: "Only when authorized.", Command: "touch {path}",
			Arguments: []orchv1.PersonalRoleToolArgument{{Name: "path", Required: true}},
		}
		link := &personalRoleLinkStub{reason: "role_revoked"}
		runner := &personalRoleRunnerStub{}
		w := personalRoleTestWorker(runner)
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		result, err := w.callPersonalRoleTool(ctx, cancel, link, deniedEnv, t.TempDir(), ports.PersonalRoleToolCall{ToolName: "write_marker", Arguments: map[string]string{"path": "should-not-exist"}})
		if err != nil || result.Allowed || result.Code != "tool_refused" || link.calls != 1 || runner.calls != 0 {
			t.Fatalf("call = %+v, %v; authorization calls %d, runner calls %d", result, err, link.calls, runner.calls)
		}
	})
}

func TestPersonalRoleCapabilityRequiresSameOwnerPersonalHostRoute(t *testing.T) {
	env := personalRoleEnvelope()
	env.Authority = &orch.ProviderAuthority{
		Origin: orch.OriginMessengerTask.Scope(), RequesterID: "owner", BudgetOwnerID: "owner",
		PersonalHostID: "owner-host", PersonalWorkerGeneration: 3,
	}
	env.SelectedRoute = &orch.ProviderRoute{ConnectionID: "personal:owner-host"}
	w := &Worker{
		link: &personalRoleHostLinkStub{personalRoleLinkStub: &personalRoleLinkStub{allowed: true}},
		cfg:  Config{HostID: "owner-host", PersonalRoleTools: personalRoleFactoryStub{}, PersonalRoleRunner: &personalRoleRunnerStub{}},
	}
	caps := ports.Capabilities{Features: []string{workParticipantMCPFeature, orch.CapabilityPersonalRoleToolsV1}}
	if code := w.personalRoleCapability(env, caps); code != "" {
		t.Fatalf("valid personal owner route refused with %q", code)
	}
	env.Authority.RequesterID = "other-person"
	if code := w.personalRoleCapability(env, caps); code != "personal_role_binding_invalid" {
		t.Fatalf("cross-person route accepted: %q", code)
	}
	env.Authority.RequesterID = "owner"
	env.SelectedRoute.ConnectionID = "platform:default"
	if code := w.personalRoleCapability(env, caps); code != "personal_role_binding_invalid" {
		t.Fatalf("platform route accepted: %q", code)
	}
	env.SelectedRoute.ConnectionID = "personal:owner-host"
	if code := w.personalRoleCapability(env, ports.Capabilities{Features: []string{workParticipantMCPFeature}}); code != "personal_role_tools_unavailable" {
		t.Fatalf("host without personal role protocol accepted: %q", code)
	}
}

// IMPL-077 G9: a pinned role without tools asks nothing of the host, so a host without personal_role_tools_v1 (and a resource
// that is not the owner's computer) takes the turn; the same host still refuses a role with tools, and a grant of another person
// is refused whatever it carries.
func TestPersonalRoleWithoutToolsNeedsNoRoleToolCapability(t *testing.T) {
	env := personalRoleEnvelope()
	env.Payload.PersonalRole.Tools = nil
	env.Authority = &orch.ProviderAuthority{Origin: orch.OriginMessengerTask.Scope(), RequesterID: "owner", BudgetOwnerID: "owner"}
	env.SelectedRoute = &orch.ProviderRoute{ConnectionID: "platform:default"}
	bare := &Worker{cfg: Config{HostID: "platform-host"}}
	if code := bare.personalRoleCapability(env, ports.Capabilities{}); code != "" {
		t.Fatalf("a role without tools was refused by a host without the role-tool protocol: %q", code)
	}
	env.Authority.RequesterID = "other-person"
	if code := bare.personalRoleCapability(env, ports.Capabilities{}); code != "personal_role_binding_invalid" {
		t.Fatalf("a grant of another person accepted: %q", code)
	}
	withTools := personalRoleEnvelope()
	withTools.Authority = &orch.ProviderAuthority{Origin: orch.OriginMessengerTask.Scope(), RequesterID: "owner", BudgetOwnerID: "owner", PersonalHostID: "platform-host", PersonalWorkerGeneration: 1}
	withTools.SelectedRoute = &orch.ProviderRoute{ConnectionID: "personal:platform-host"}
	if code := bare.personalRoleCapability(withTools, ports.Capabilities{Features: []string{workParticipantMCPFeature}}); code != "personal_role_tools_unavailable" {
		t.Fatalf("a role with tools reached a host without the role-tool protocol: %q", code)
	}
	withTools.SelectedRoute = &orch.ProviderRoute{ConnectionID: "platform:default"}
	if code := bare.personalRoleCapability(withTools, ports.Capabilities{Features: []string{workParticipantMCPFeature, orch.CapabilityPersonalRoleToolsV1}}); code != "personal_role_binding_invalid" {
		t.Fatalf("a role with tools reached a resource that is not the owner's computer: %q", code)
	}
}

func TestPersonalRoleImageOutputRequiresCurrentHostCapability(t *testing.T) {
	baseFeatures := []string{workParticipantMCPFeature, orch.CapabilityPersonalRoleToolsV1}
	env := personalRoleEnvelope()
	tool := &env.Payload.PersonalRole.Tools[0]
	tool.ImageOutputVersion = orchv1.PersonalRoleImageOutputVersionPNGBase64V1

	legacyHost := &Worker{
		link: &personalRoleHostLinkStub{personalRoleLinkStub: &personalRoleLinkStub{allowed: true}},
		cfg:  Config{HostID: "owner-host", PersonalRoleTools: personalRoleFactoryStub{}, PersonalRoleRunner: &personalRoleRunnerStub{}},
	}
	if code := legacyHost.personalRoleCapability(env, ports.Capabilities{Features: baseFeatures}); code != "personal_role_image_output_unavailable" {
		t.Fatalf("legacy host accepted image output: %q", code)
	}

	currentFeatures := append(slices.Clone(baseFeatures), orch.CapabilityPersonalRoleImageOutputV1)
	currentHost := &Worker{
		link: &personalRoleHostLinkStub{personalRoleLinkStub: &personalRoleLinkStub{allowed: true}},
		cfg:  Config{HostID: "owner-host", PersonalRoleTools: personalRoleFactoryStub{}, PersonalRoleRunner: &imagePersonalRoleRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}},
	}
	if code := currentHost.personalRoleCapability(env, ports.Capabilities{Features: currentFeatures}); code != "" {
		t.Fatalf("current image-capable host refused the frozen tool: %q", code)
	}

	legacyGrant := personalRoleEnvelope()
	if code := legacyHost.personalRoleCapability(legacyGrant, ports.Capabilities{Features: baseFeatures}); code != "" {
		t.Fatalf("legacy text-only host refused a version-zero tool: %q", code)
	}
}

type personalRoleProbeExecutor struct{ features []string }

func (e personalRoleProbeExecutor) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "binary", Features: e.features}, nil
}

func (personalRoleProbeExecutor) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, nil
}

func TestProbeAdvertisesPersonalRoleToolsOnlyWhenFullyWired(t *testing.T) {
	exec := personalRoleProbeExecutor{features: []string{workParticipantMCPFeature}}
	w := New(&personalRoleHostLinkStub{personalRoleLinkStub: &personalRoleLinkStub{allowed: true}}, Config{
		Executors: map[string]ports.CLIExecutor{"codex": exec}, PersonalRoleTools: personalRoleFactoryStub{},
		PersonalRoleRunner: &personalRoleRunnerStub{},
	}, slog.New(slog.DiscardHandler))
	infos := w.Probe(t.Context())
	if len(infos) != 1 {
		t.Fatalf("probe returned %d executors", len(infos))
	}
	var announced []string
	if err := json.Unmarshal(infos[0].Capabilities, &announced); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(announced, orch.CapabilityPersonalRoleToolsV1) {
		t.Fatalf("fully wired host did not advertise the role protocol: %v", announced)
	}
	if slices.Contains(announced, orch.CapabilityPersonalRoleImageOutputV1) {
		t.Fatalf("text-only runner advertised image output support: %v", announced)
	}
	if slices.Contains(announced, orch.CapabilityFileChanges) {
		t.Fatal("host without a file-change journal advertised support")
	}

	w.cfg.FileChanges = NewFileChanges(&fileChangeJournalStub{}, fileChangeSinkFunc(nil), slog.New(slog.DiscardHandler))
	w.cfg.PersonalRoleRunner = &imagePersonalRoleRunnerStub{personalRoleRunnerStub: &personalRoleRunnerStub{}}
	infos = w.Probe(t.Context())
	if err := json.Unmarshal(infos[0].Capabilities, &announced); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(announced, orch.CapabilityPersonalRoleImageOutputV1) {
		t.Fatalf("image-capable runner did not advertise the typed output protocol: %v", announced)
	}
	if !slices.Contains(announced, orch.CapabilityFileChanges) {
		t.Fatal("host with a journal and sync link did not advertise file changes")
	}

	w.cfg.PersonalRoleRunner = nil
	infos = w.Probe(t.Context())
	if err := json.Unmarshal(infos[0].Capabilities, &announced); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(announced, orch.CapabilityPersonalRoleToolsV1) || slices.Contains(announced, orch.CapabilityFileChanges) {
		t.Fatalf("host without runner advertised the role protocol: %v", announced)
	}
}
