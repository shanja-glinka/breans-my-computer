package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// telegramServers records what a Work attempt asks of the Telegram server factory and keeps the service it was given.
type telegramServers struct {
	mu    sync.Mutex
	tools []string
	scope string
	svc   ports.TelegramToolService
}

func (f *telegramServers) Start(_ context.Context, tools []string, scope string, svc ports.TelegramToolService) (ports.ToolSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tools, f.scope, f.svc = slices.Clone(tools), scope, svc
	return telegramSession{}, nil
}

type telegramSession struct{}

func (telegramSession) Address() string { return "http://127.0.0.1:1235/mcp" }
func (telegramSession) Token() string   { return "telegram-token" }
func (telegramSession) Close() error    { return nil }

// workTelegramClient is a Telegram client that is logged in and keeps the random ids of what it sent.
type workTelegramClient struct {
	ports.TelegramClient
	mu  sync.Mutex
	ids []int64
}

func (c *workTelegramClient) Status(context.Context) (ports.TelegramStatus, error) {
	return ports.TelegramStatus{Configured: true, LoggedIn: true, Self: ports.TelegramPeer{Ref: "user:1", Kind: ports.TelegramPeerUser, Title: "Me"}}, nil
}

func (c *workTelegramClient) Resolve(_ context.Context, ref string) (ports.TelegramPeer, error) {
	return ports.TelegramPeer{Ref: ref, Kind: ports.TelegramPeerUser, Title: "Saved messages"}, nil
}

func (c *workTelegramClient) Send(_ context.Context, s ports.TelegramSend) (ports.TelegramSent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids = append(c.ids, s.RandomID)
	return ports.TelegramSent{MessageID: 9, PeerRef: "user:1"}, nil
}

// workTelegramCore is the work core of the test: it grants every write and keeps the binding it was asked under.
type workTelegramCore struct {
	mu       sync.Mutex
	bindings []ports.WorkParticipantBinding
	calls    []ports.TelegramWriteCall
	reports  []ports.TelegramWriteReceipt
	// probes are the read-scope probes the host sent before it offered the tools; refuseScope, when set, answers each one.
	probes      []ports.WorkParticipantBinding
	refuseScope error
}

func (c *workTelegramCore) TelegramAuthorize(_ context.Context, b ports.WorkParticipantBinding, call ports.TelegramWriteCall) (ports.TelegramWriteGrant, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call.Tool == ports.TelegramReadScopeTool {
		c.probes = append(c.probes, b)
		if c.refuseScope != nil {
			return ports.TelegramWriteGrant{}, c.refuseScope
		}
		return ports.TelegramWriteGrant{GrantID: "read-scope", RandomID: 1}, nil
	}
	c.bindings, c.calls = append(c.bindings, b), append(c.calls, call)
	return ports.TelegramWriteGrant{GrantID: "work-grant", RandomID: 55}, nil
}

func (c *workTelegramCore) TelegramReport(_ context.Context, _ ports.WorkParticipantBinding, _ ports.TelegramWriteGrant, r ports.TelegramWriteReceipt) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, r)
	return nil
}

// telegramTurnCLI is the participant CLI of the lifecycle tests that also keeps the turn it was started with.
type telegramTurnCLI struct {
	participantCLI
	seen *ports.Turn
}

func (c telegramTurnCLI) RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	*c.seen = turn
	return c.participantCLI.RunWorkspace(ctx, turn, ws, events)
}

func runWorkTelegramAttempt(t *testing.T, core ports.WorkTelegramCaller) (ports.Turn, *telegramServers, *workTelegramClient) {
	t.Helper()
	l := &link{}
	caller, factory := &participantCaller{l: l}, &participantFactory{l: l}
	var turn ports.Turn
	exec := telegramTurnCLI{participantCLI{cli: &cli{l: l, digest: "d1"}, factory: factory, t: t}, &turn}
	client, servers := &workTelegramClient{}, &telegramServers{}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": exec},
		Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{},
		Now: func() time.Time { return time.Unix(0, generation) }, Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
		WorkCore:              func() hostworker.WorkCoreState { return hostworker.WorkCoreState{Enabled: true, Live: true} },
		WorkParticipantCaller: caller, WorkParticipantTools: factory,
		Personal: true, Telegram: hostworker.NewTelegramTools(client, nil), TelegramServers: servers, WorkTelegram: core,
	}, slog.New(slog.DiscardHandler))
	w.Probe(t.Context())
	if err := w.Register(t.Context()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Authority.Origin, env.Authority.PersonalHostID, env.Authority.PersonalWorkerGeneration = orch.OriginCoreWork.Scope(), "h", 1
	env.Authority.WorkspaceMode = "none"
	env.Authority.RequesterID, env.Authority.BudgetOwnerID = "owner", "owner"
	// The credential belongs to another person than the requester, so no computer-help server is started for this attempt.
	env.SelectedRoute.CredentialOwnerID = "other"
	env.Authority.AllowedRoutes = []orch.ProviderRoute{*env.SelectedRoute}
	env.Payload.WorkAttempt = &coreports.WorkAttemptRef{WorkID: "work-1", ExecutionRequestID: "request-1"}
	env.Payload.WorkSkillNames = coreports.WorkParticipantSkillsV1()
	w.Handle(t.Context(), env)
	return turn, servers, client
}

// A personal Work attempt with the work core's gate is offered every Telegram tool, and a write it makes asks the work core under the binding
// of the attempt, with the attempt as its scope.
func TestWorkAttemptWritesGoThroughTheWorkCoreGate(t *testing.T) {
	t.Parallel()
	core := &workTelegramCore{}
	turn, servers, client := runWorkTelegramAttempt(t, core)
	if len(core.probes) != 1 || core.probes[0].HostAttemptID != "a1" {
		t.Fatalf("the attempt was offered Telegram without the work core admitting it: %+v", core.probes)
	}
	if !slices.Equal(turn.TelegramTools, ports.TelegramToolNames()) || turn.TelegramMCPAddress == "" || servers.scope != "a1" {
		t.Fatalf("tools %v scope %q address %q", turn.TelegramTools, servers.scope, turn.TelegramMCPAddress)
	}
	out, err := servers.svc.Call(t.Context(), ports.TelegramToolSend, servers.scope, json.RawMessage(`{"peer":"me","text":"hi"}`))
	if err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	if len(core.bindings) != 1 || core.bindings[0].Ref.WorkID != "work-1" || core.bindings[0].Ref.ExecutionRequestID != "request-1" ||
		core.bindings[0].HostAttemptID != "a1" || core.bindings[0].HostFence != "7" || core.calls[0].Tool != ports.TelegramToolSend {
		t.Fatalf("the work core was asked %+v %+v", core.bindings, core.calls)
	}
	if len(client.ids) != 1 || client.ids[0] != 55 || len(core.reports) != 1 || core.reports[0].Status != ports.TelegramWriteConfirmed ||
		core.reports[0].Peer != "Saved messages" {
		t.Fatalf("random ids %v, reports %+v", client.ids, core.reports)
	}
}

// Without the work core's link a Work attempt has no proof of its audience, so it is offered no Telegram tool at all, the reads included.
func TestWorkAttemptWithoutTheWorkCoreIsOfferedNoTelegramTool(t *testing.T) {
	t.Parallel()
	turn, servers, _ := runWorkTelegramAttempt(t, nil)
	if len(turn.TelegramTools) != 0 || turn.TelegramMCPAddress != "" || servers.svc != nil {
		t.Fatalf("tools %v address %q", turn.TelegramTools, turn.TelegramMCPAddress)
	}
}

// A Work attempt the work core does not admit for the owner's own assignment reads no chat either: the audience a write is held to holds the
// reads too (IMPL-084 R1-A13).
func TestWorkAttemptRefusedByTheWorkCoreIsOfferedNoTelegramTool(t *testing.T) {
	t.Parallel()
	core := &workTelegramCore{refuseScope: &ports.TelegramWriteRefused{Code: "telegram_write_needs_owner_request", Message: "Not for this Work."}}
	turn, servers, _ := runWorkTelegramAttempt(t, core)
	if len(turn.TelegramTools) != 0 || turn.TelegramMCPAddress != "" || servers.svc != nil {
		t.Fatalf("tools %v address %q", turn.TelegramTools, turn.TelegramMCPAddress)
	}
	if len(core.probes) != 1 || core.probes[0].HostAttemptID != "a1" || len(core.calls) != 0 {
		t.Fatalf("probes %+v, calls %+v", core.probes, core.calls)
	}
}
