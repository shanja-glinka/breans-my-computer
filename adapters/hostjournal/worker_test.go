package hostjournal_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// Real worker + disk adapter tests stay outside app so the app only depends on ports.
type link struct {
	mu          sync.Mutex
	calls       []string
	receipts    []orch.Receipt
	staleBeat   bool
	cancelAfter int
	beats       int
}

func (l *link) log(s string) { l.mu.Lock(); l.calls = append(l.calls, s); l.mu.Unlock() }

func (l *link) Register(_ context.Context, r ports.HostRegistration) (result ports.RegistrationResult, lease, poll time.Duration, err error) {
	result.Generation = r.Generation
	for _, p := range r.Principals {
		result.Bindings = append(result.Bindings, ports.BindingResult{ID: p.ID, Status: ports.BindingAccepted})
	}
	return result, time.Second, time.Second, nil
}

func (l *link) PollCommands(context.Context) ([]ports.HostCommand, error) { return nil, nil }

func (l *link) UpdateCommand(context.Context, string, ports.HostCommandUpdate) error { return nil }

func (l *link) Poll(context.Context) (ports.Envelope, bool, error) {
	return ports.Envelope{}, false, nil
}

func (l *link) Heartbeat(context.Context, string, int64) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, "heartbeat")
	l.beats++
	if l.staleBeat {
		return false, orch.ErrStaleFence
	}
	return l.cancelAfter > 0 && l.beats > l.cancelAfter, nil
}

func (l *link) Dispatching(context.Context, string, int64) error { l.log("dispatching"); return nil }

func (l *link) Receipts(_ context.Context, _ string, r []orch.Receipt) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.receipts = append(l.receipts, r...)
	l.calls = append(l.calls, "receipt:"+string(r[0].Kind))
	return nil
}

type cli struct {
	l      *link
	err    error
	digest string
	hang   bool
	effort string
}

func (c *cli) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: c.digest}, nil
}

func (c *cli) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.l.log("spawn")
	c.l.mu.Lock()
	c.effort = turn.Effort
	c.l.mu.Unlock()
	events <- ports.TurnEvent{Type: "turn.started"}
	if c.hang {
		<-ctx.Done()
		return ports.TurnResult{}, ctx.Err()
	}
	if c.err != nil {
		return ports.TurnResult{}, c.err
	}
	return ports.TurnResult{Output: []byte(`{}`), Usage: &orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: 1, Complete: true}}, nil
}

// generation is the fixed registration generation of the test clock.
const generation = int64(1_700_000_000_000_000_000)

func envelope() ports.Envelope {
	route := orch.ProviderRoute{ConnectionID: "connection", ConnectionGeneration: 1, GrantID: "grant", GrantGeneration: 1, PolicyID: "policy", PolicyRevision: 1, CredentialOwnerID: "owner", CredentialGeneration: 1, PrincipalID: "h-codex", CredentialVersion: "v1", Provider: "codex", AuthKind: "cli_login", Executor: "codex", Model: "model", CapabilityRevision: 1}
	authority := &orch.ProviderAuthority{Origin: "thread", ContainerID: "container", IntentID: "intent", SubjectID: "subject", RequesterID: "requester", BudgetOwnerID: "budget", AgentID: "agent", BehaviorVersion: 1, FundingPlanID: "funding", FundingRevision: 1, RootOperationID: "root", WorkClass: "dialogue", ContextRevisionID: "revision", ContextManifestDigest: "digest", VisibilityEpoch: 1, Bounds: orch.ProviderBounds{InputTokens: 1000, OutputTokens: 1000, MaxInputBytes: 1 << 20, DurationMS: 30000}, AllowedRoutes: []orch.ProviderRoute{route}}
	return ports.Envelope{
		Mode: ports.ModeStart, Model: "model", Authority: authority, SelectedRoute: &route, Payload: ports.Payload{ContextMode: "reconstruct", ContextRevisionID: "revision", ContextManifestDigest: "digest", ContextVisibilityEpoch: 1, ContextInputBytes: 1}, Limits: ports.Limits{TimeoutMS: 30000},
		AttemptID: "a1", Fence: 7, Executor: "codex", Tools: "none", SpecDigest: []byte("d"), LeaseTTL: 600 * time.Millisecond,
		PrincipalID: "h-codex", CredentialVersion: "v1", HostGeneration: generation,
		Permit: ports.Permit{AttemptID: "a1", SpecDigest: []byte("d"), ReservationKey: "r"},
	}
}

type credentials struct{}

func (credentials) Version(context.Context, string) (string, error) { return "v1", nil }

// noCredentials is a host whose principal never logged in.

func kinds(l *link) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

func journal(t *testing.T) *hostjournal.Journal {
	t.Helper()
	j, err := hostjournal.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Errorf("close journal: %v", err)
		}
	})
	return j
}

type failingReceipts struct {
	*link
	fail bool
}

func (l *failingReceipts) Receipts(ctx context.Context, id string, r []orch.Receipt) error {
	if l.fail {
		return errors.New("offline")
	}
	return l.link.Receipts(ctx, id, r)
}

func TestRestartReplaysResultWithoutRunningInferenceAgain(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j, err := hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	base := &link{}
	transport := &failingReceipts{link: base, fail: true}
	c := &cli{l: base, digest: "x"}
	cfg := hostworker.Config{HostID: "h", StateRoot: t.TempDir(), Journal: j, Executors: map[string]ports.CLIExecutor{"codex": c}, Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) }}
	w := hostworker.New(transport, cfg, slog.New(slog.DiscardHandler))
	if err = w.Register(ctx); err != nil {
		t.Fatal(err)
	}
	w.Handle(ctx, envelope())
	if got := kinds(base); !slices.Contains(got, "spawn") {
		t.Fatalf("calls %v", got)
	}
	if err = j.Close(); err != nil {
		t.Fatal(err)
	}
	j, err = hostjournal.New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Errorf("close journal: %v", err)
		}
	})
	cfg.Journal = j
	transport.fail = false
	restarted := hostworker.New(transport, cfg, slog.New(slog.DiscardHandler))
	if err = restarted.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if err = j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err = restarted.Replay(ctx); err != nil {
		t.Fatal(err)
	}
	restarted.Handle(ctx, envelope())
	spawnCount := 0
	for _, call := range kinds(base) {
		if call == "spawn" {
			spawnCount++
		}
	}
	if spawnCount != 1 {
		t.Fatalf("inference executed %d times", spawnCount)
	}
	results := 0
	for _, r := range base.receipts {
		if r.Kind == orch.ReceiptResult {
			results++
		}
	}
	if results != 1 {
		t.Fatalf("results %d", results)
	}
	pending, err := j.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending %+v %v", pending, err)
	}
}

type startupLink struct {
	*link
	cancel context.CancelFunc
}

func (l *startupLink) Poll(context.Context) (ports.Envelope, bool, error) {
	l.log("poll")
	l.cancel()
	return ports.Envelope{}, false, nil
}

func TestRunRecoversDispatchBeforePollingWithoutInference(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j := journal(t)
	if _, err := j.Begin(ctx, "a1", 7); err != nil {
		t.Fatal(err)
	}
	if err := j.Dispatch(ctx, "a1", 7); err != nil {
		t.Fatal(err)
	}
	l := &startupLink{link: &link{}, cancel: cancel}
	c := &cli{l: l.link, digest: "x"}
	w := hostworker.New(l, hostworker.Config{HostID: "h", Journal: j, StateRoot: t.TempDir(), Executors: map[string]ports.CLIExecutor{"codex": c}}, slog.New(slog.DiscardHandler))
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	calls := kinds(l.link)
	if len(calls) != 2 || calls[0] != "receipt:error" || calls[1] != "poll" {
		t.Fatalf("startup calls %v", calls)
	}
	if !strings.Contains(string(l.receipts[0].Body), "dispatch_interrupted") {
		t.Fatalf("recovery %+v", l.receipts)
	}
}

// Home gives the turn a synthetic login folder; the journal test runs no CLI.
func (credentials) Home(context.Context, string) (string, error) { return "/synthetic-login-home", nil }
