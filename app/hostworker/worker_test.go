package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type link struct {
	mu          sync.Mutex
	calls       []string
	receipts    []orch.Receipt
	staleBeat   bool
	cancelAfter int
	beats       int
	// registrations are the inventories the worker announced, in order.
	registrations []ports.HostRegistration
	// failRegistrations makes that many of the next registrations fail after they were recorded.
	failRegistrations int
}

func (l *link) log(s string) { l.mu.Lock(); l.calls = append(l.calls, s); l.mu.Unlock() }

func (l *link) Register(_ context.Context, r ports.HostRegistration) (result ports.RegistrationResult, lease, poll time.Duration, err error) {
	l.mu.Lock()
	l.registrations = append(l.registrations, r)
	fail := l.failRegistrations > 0
	if fail {
		l.failRegistrations--
	}
	l.mu.Unlock()
	if fail {
		return result, 0, 0, errors.New("orchestrator unreachable")
	}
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

// memoryJournal is the app test double of the journal port; disk/restart
// behavior belongs to hostjournal's real adapter consumer tests.
type memoryJournal struct {
	mu       sync.Mutex
	attempts map[string]bool
	receipts []orch.Receipt
}

func journal(t *testing.T) *memoryJournal {
	t.Helper()
	return &memoryJournal{attempts: map[string]bool{}}
}

func (j *memoryJournal) Begin(_ context.Context, id string, fence int64) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	key := fmt.Sprintf("%s/%d", id, fence)
	if j.attempts[key] {
		return false, nil
	}
	j.attempts[key] = true
	return true, nil
}
func (j *memoryJournal) Dispatch(context.Context, string, int64) error { return nil }
func (j *memoryJournal) Recover(context.Context) error                 { return nil }
func (j *memoryJournal) Put(_ context.Context, r orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.receipts = append(j.receipts, r)
	return nil
}

func (j *memoryJournal) Pending(context.Context) ([]orch.Receipt, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.receipts), nil
}

func (j *memoryJournal) Ack(_ context.Context, r orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.receipts = slices.DeleteFunc(j.receipts, func(p orch.Receipt) bool {
		return p.AttemptID == r.AttemptID && p.Fence == r.Fence && p.Kind == r.Kind && p.Seq == r.Seq
	})
	return nil
}

type selectiveFailureJournal struct {
	*memoryJournal
	mu        sync.Mutex
	failKinds map[orch.ReceiptKind]error
	attempted []orch.ReceiptKind
}

func (j *selectiveFailureJournal) Put(ctx context.Context, r orch.Receipt) error {
	j.mu.Lock()
	j.attempted = append(j.attempted, r.Kind)
	failure := j.failKinds[r.Kind]
	j.mu.Unlock()
	if failure != nil {
		return failure
	}
	return j.memoryJournal.Put(ctx, r)
}

func (j *selectiveFailureJournal) attemptedKinds() []orch.ReceiptKind {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]orch.ReceiptKind(nil), j.attempted...)
}

type credentials struct{}

func (credentials) Version(context.Context, string) (string, error) { return "v1", nil }

// noCredentials is a host whose principal never logged in.
type noCredentials struct{}

func (noCredentials) Version(context.Context, string) (string, error) { return "", nil }

// SM-A10 step 1: a cli_login binding without a credential never runs a turn,
// even when the Orchestrator sends the matching (empty) version.
func TestHostRefusesEnvelopeOfUnauthenticatedBinding(t *testing.T) {
	t.Parallel()
	l := &link{}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": &cli{l: l, digest: "x"}}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: noCredentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.CredentialVersion = ""
	w.Handle(context.Background(), env)
	got := kinds(l)
	if len(got) != 1 || got[0] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), "credential_missing") {
		t.Fatalf("calls %v receipts %v", got, l.receipts)
	}
}

// registered builds a worker whose one Codex principal the fake Orchestrator accepted.
func registered(t *testing.T, l ports.HostLink, executors map[string]ports.CLIExecutor) *hostworker.Worker {
	t.Helper()
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: executors, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func worker(t *testing.T, l *link, c *cli) *hostworker.Worker {
	t.Helper()
	return registered(t, l, map[string]ports.CLIExecutor{"codex": c})
}

func kinds(l *link) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

func TestHostDispatchesOnlyAfterAckAndReportsUsageOnce(t *testing.T) {
	t.Parallel()
	l := &link{}
	worker(t, l, &cli{l: l, digest: "x"}).Handle(context.Background(), envelope())
	got := kinds(l)
	want := []string{"heartbeat", "dispatching", "spawn", "receipt:progress", "receipt:usage", "receipt:result"}
	if len(got) < len(want) {
		t.Fatalf("calls %v", got)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("calls %v, want prefix %v", got, want)
		}
	}
}

type nativeCaptureProbe struct{ captures int }

func (s *nativeCaptureProbe) Capture(context.Context, contextstate.NativeBinding, ports.NativeFiles) (contextstate.NativeReference, error) {
	s.captures++
	return contextstate.NativeReference{ManifestDigest: "sha256:" + strings.Repeat("a", 64)}, nil
}

func (*nativeCaptureProbe) Inspect(context.Context, contextstate.NativeReference) (contextstate.NativeManifest, error) {
	return contextstate.NativeManifest{}, nil
}

func (*nativeCaptureProbe) Restore(context.Context, contextstate.NativeReference, contextstate.NativeBinding, *os.Root, string) error {
	return nil
}

type nativeCaptureCLI struct {
	runs    int
	exports int
}

func (*nativeCaptureCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{
		Executor: "fake", CLIVersion: "synthetic", BinaryDigest: "synthetic-digest",
		Features: []string{contextstate.SyntheticFileContract},
	}, nil
}

func (c *nativeCaptureCLI) Run(_ context.Context, _ ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.runs++
	events <- ports.TurnEvent{Type: "turn.started"}
	return ports.TurnResult{
		Output: []byte(`{}`), NativeHandle: "native-id",
		Usage: &orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: 1, Complete: true},
	}, nil
}

func (c *nativeCaptureCLI) NativeFiles(_ context.Context, turn ports.Turn, _ ports.TurnResult) (ports.NativeFiles, error) {
	c.exports++
	root, err := os.OpenRoot(turn.Workdir)
	return ports.NativeFiles{Root: root, Paths: []string{"sessions/native-id.jsonl"}}, err
}

func nativeCaptureEnvelope() ports.Envelope {
	route := orch.ProviderRoute{
		ConnectionID: "connection", ConnectionGeneration: 1, GrantID: "grant", GrantGeneration: 1,
		PolicyID: "policy", PolicyRevision: 1, CredentialOwnerID: "owner", CredentialGeneration: 1,
		PrincipalID: "h-fake", CredentialVersion: "fake-login-generation", Provider: "fake", AuthKind: "fake",
		Executor: "fake", Model: "fixture", CapabilityRevision: 1,
	}
	return ports.Envelope{
		AttemptID: "native-attempt", JobID: "native-job", Fence: 1, PrincipalID: route.PrincipalID, Effort: "medium",
		CredentialVersion: route.CredentialVersion, HostGeneration: generation, Executor: "fake", Model: "fixture",
		Mode: ports.ModeStart, Tools: "none", SelectedRoute: &route,
		Authority: &orch.ProviderAuthority{
			Origin: "thread", ContainerID: "container", IntentID: "intent", SubjectID: "subject", RequesterID: "requester",
			BudgetOwnerID: "budget", AgentID: "agent", BehaviorVersion: 1, FundingPlanID: "funding", FundingRevision: 1,
			RootOperationID: "root", WorkClass: "dialogue", ContextRevisionID: "revision", ContextManifestDigest: "source-digest",
			VisibilityEpoch: 1, Bounds: orch.ProviderBounds{InputTokens: 1000, OutputTokens: 1000, MaxInputBytes: 1024, DurationMS: 10000},
			AllowedRoutes: []orch.ProviderRoute{route},
		},
		Session: &ports.EnvelopeSession{BindingID: "binding", Generation: 1},
		Payload: ports.Payload{
			UserPrompt: "complete permitted canonical input", ContextMode: "reconstruct", ContextRevisionID: "revision",
			ContextManifestDigest: "source-digest", ContextVisibilityEpoch: 1, ContextInputBytes: 34,
			BehaviorDigest: "behavior-digest", ProfileDigest: []byte("profile-digest"),
		},
		SpecDigest: []byte("spec"), Permit: ports.Permit{AttemptID: "native-attempt", SpecDigest: []byte("spec")},
		Limits: ports.Limits{TimeoutMS: 10000, MaxOutputBytes: 1024},
	}
}

func nativeWorker(t *testing.T, link ports.HostLink, receiptJournal ports.ReceiptJournal, store ports.NativeStateStore, executor *nativeCaptureCLI) *hostworker.Worker {
	t.Helper()
	w := hostworker.New(link, hostworker.Config{
		HostID: "host", StateRoot: t.TempDir(), Journal: receiptJournal, NativeStateStore: store,
		Executors:  map[string]ports.CLIExecutor{"fake": executor},
		Principals: []ports.PrincipalInfo{{ID: "h-fake", Provider: "fake", AuthMode: "fake", CredentialVersion: "fake-login-generation", Executors: []string{"fake"}}},
		Now:        func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestHostUsagePersistenceFailureWithholdsNativeCaptureAndResult(t *testing.T) {
	t.Parallel()
	t.Run("control setup reaches native capture when usage is durable", func(t *testing.T) {
		l, executor, store := &link{}, &nativeCaptureCLI{}, &nativeCaptureProbe{}
		w := nativeWorker(t, l, journal(t), store, executor)
		w.Handle(context.Background(), nativeCaptureEnvelope())
		if executor.runs != 1 || executor.exports != 1 || store.captures != 1 || !slices.Contains(kinds(l), "receipt:result") {
			t.Fatalf("control run did not reach capture/result: runs=%d exports=%d captures=%d calls=%v", executor.runs, executor.exports, store.captures, kinds(l))
		}
	})
	t.Run("failed usage write is terminal for this dispatch", func(t *testing.T) {
		l, executor, store := &link{}, &nativeCaptureCLI{}, &nativeCaptureProbe{}
		j := &selectiveFailureJournal{
			memoryJournal: journal(t),
			failKinds:     map[orch.ReceiptKind]error{orch.ReceiptUsage: errors.New("synthetic usage journal outage")},
		}
		w := nativeWorker(t, l, j, store, executor)
		env := nativeCaptureEnvelope()
		w.Handle(context.Background(), env)
		w.Handle(context.Background(), env) // duplicate delivery may replay, never rerun the provider
		if executor.runs != 1 || executor.exports != 0 || store.captures != 0 {
			t.Fatalf("failed usage handling reran/captured: runs=%d exports=%d captures=%d", executor.runs, executor.exports, store.captures)
		}
		if got, want := j.attemptedKinds(), []orch.ReceiptKind{orch.ReceiptProgress, orch.ReceiptUsage}; !slices.Equal(got, want) {
			t.Fatalf("receipt writes after failed usage: got %v want %v", got, want)
		}
		if got, want := kinds(l), []string{"heartbeat", "dispatching", "receipt:progress"}; !slices.Equal(got, want) {
			t.Fatalf("failed usage produced a terminal receipt or replay: got %v want %v", got, want)
		}
	})
}

type toolEnabledLink struct{ *link }

func (*toolEnabledLink) ProductTool(context.Context, string, int64, producttools.Call) (producttools.Result, error) {
	return producttools.Result{}, nil
}

type toolSessionStub struct{}

func (toolSessionStub) Address() string { return "http://127.0.0.1:1" }
func (toolSessionStub) Token() string   { return "synthetic-token" }
func (toolSessionStub) Close() error    { return nil }

type toolServerFactoryStub struct{}

func (toolServerFactoryStub) Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.ToolSession, error) {
	return toolSessionStub{}, nil
}

type progressFailureCLI struct {
	runs   int
	sent   int
	digest string
}

func (c *progressFailureCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: c.digest}, nil
}

func (c *progressFailureCLI) Run(ctx context.Context, _ ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.runs++
	for range 300 {
		select {
		case events <- ports.TurnEvent{Type: "stream.progress"}:
			c.sent++
		case <-ctx.Done():
			return ports.TurnResult{}, ctx.Err()
		}
	}
	return ports.TurnResult{Output: []byte(`{}`), Usage: &orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: 1, Complete: true}}, nil
}

func TestHostProgressReceiptFailuresDoNotCancelOrStopDraining(t *testing.T) {
	t.Parallel()
	l := &toolEnabledLink{link: &link{}}
	journal := &selectiveFailureJournal{
		memoryJournal: journal(t),
		failKinds:     map[orch.ReceiptKind]error{orch.ReceiptProgress: errors.New("synthetic diagnostic journal outage")},
	}
	executor := &progressFailureCLI{digest: "x"}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal, ToolServers: toolServerFactoryStub{},
		Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Tools = producttools.Catalog
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		w.Handle(ctx, env)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("diagnostic progress persistence failure blocked or cancelled stream draining")
	}
	if executor.runs != 1 || executor.sent != 300 {
		t.Fatalf("CLI stream was not fully drained: runs=%d sent=%d", executor.runs, executor.sent)
	}
	var progressAttempts int
	for _, kind := range journal.attemptedKinds() {
		if kind == orch.ReceiptProgress {
			progressAttempts++
		}
	}
	if progressAttempts != 257 { // one tool-capability diagnostic and the 256-attempt stream bound
		t.Fatalf("diagnostic progress sends=%d, want 257", progressAttempts)
	}
	if got, want := kinds(l.link), []string{"heartbeat", "dispatching", "receipt:usage", "receipt:result"}; !slices.Equal(got, want) {
		t.Fatalf("diagnostic write failures stopped the CLI or suppressed final receipts: got %v want %v", got, want)
	}
}

// D-74: a job queued before the effort limit never reaches a provider CLI
// above high; levels at or below it pass unchanged.
func TestHostNeverPassesEffortAboveHigh(t *testing.T) {
	t.Parallel()
	for effort, want := range map[string]string{"ultra": "high", "max": "high", "xhigh": "high", "high": "high", "low": "low", "": ""} {
		l := &link{}
		c := &cli{l: l, digest: "x"}
		env := envelope()
		env.Effort = effort
		worker(t, l, c).Handle(context.Background(), env)
		l.mu.Lock()
		got := c.effort
		l.mu.Unlock()
		if got != want {
			t.Fatalf("effort %q reached the CLI as %q, want %q", effort, got, want)
		}
	}
}

func TestHostRejectsUnapprovedEffortBeforeProviderSpawn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*ports.Envelope)
	}{
		{
			name: "legacy claim",
			setup: func(env *ports.Envelope) {
				env.Authority.WorkClass = "foreground"
				env.Effort = "xhigh"
				env.Model = models.TestSol
				env.SelectedRoute.Model = env.Model
				env.Authority.Runtime = nil
			},
		},
		{
			name: "expanded effort on platform route",
			setup: func(env *ports.Envelope) {
				env.Authority.WorkClass = "foreground"
				env.Authority.BudgetOwnerID = "owner"
				env.Effort = "xhigh"
				env.Model = models.TestSol
				env.SelectedRoute.Model = env.Model
				env.Authority.Runtime = &orch.ProviderRuntime{
					PolicyVersion: 1, Executor: "codex", Model: env.Model, Effort: env.Effort,
					PersonalRuntimeAuthorized: true,
				}
				env.Authority.PersonalHostID = "host-1"
				env.Authority.PersonalWorkerGeneration = 4
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &link{}
			c := &cli{l: l, digest: "x"}
			env := envelope()
			tc.setup(&env)
			worker(t, l, c).Handle(context.Background(), env)
			if slices.Contains(kinds(l), "dispatching") || slices.Contains(kinds(l), "spawn") {
				t.Fatalf("unapproved runtime reached provider: %v", kinds(l))
			}
			if got := kinds(l); len(got) == 0 || got[len(got)-1] != "receipt:no_send" {
				t.Fatalf("unapproved runtime did not produce no_send: %v", got)
			}
			l.mu.Lock()
			gotEffort := c.effort
			l.mu.Unlock()
			if gotEffort != "" {
				t.Fatalf("provider recorded effort %q despite refusal", gotEffort)
			}
		})
	}
}

func TestHostRefusesEnvelopeWithoutMatchingPermit(t *testing.T) {
	t.Parallel()
	l := &link{}
	env := envelope()
	env.Permit.SpecDigest = []byte("other")
	worker(t, l, &cli{l: l, digest: "x"}).Handle(context.Background(), env)
	if got := kinds(l); len(got) != 1 || got[0] != "receipt:no_send" {
		t.Fatalf("permit mismatch must end in no_send without dispatch: %v", got)
	}
}

func TestHostStopsOnStaleFenceBeforeSpawn(t *testing.T) {
	t.Parallel()
	l := &link{staleBeat: true}
	worker(t, l, &cli{l: l, digest: "x"}).Handle(context.Background(), envelope())
	for _, c := range kinds(l) {
		if c == "dispatching" || c == "spawn" || c == "receipt:result" {
			t.Fatalf("stale fence must stop before dispatch: %v", kinds(l))
		}
	}
}

func TestHostReportsNoSendWhenCLINeverStarted(t *testing.T) {
	t.Parallel()
	l := &link{}
	worker(t, l, &cli{l: l, digest: "x", err: errors.Join(ports.ErrNotStarted, errors.New("missing binary"))}).Handle(context.Background(), envelope())
	got := kinds(l)
	if got[len(got)-1] != "receipt:no_send" {
		t.Fatalf("got %v", got)
	}
}

func TestHostCancelsRunningTurnOnRequest(t *testing.T) {
	t.Parallel()
	l := &link{cancelAfter: 1}
	worker(t, l, &cli{l: l, digest: "x", hang: true}).Handle(context.Background(), envelope())
	got := kinds(l)
	if got[len(got)-1] != "receipt:cancelled" {
		t.Fatalf("got %v", got)
	}
}

type lossyLink struct {
	*link
	dispatchErr error
	leaseLost   bool
}

func (l *lossyLink) Dispatching(ctx context.Context, id string, fence int64) error {
	if l.dispatchErr != nil {
		l.log("dispatching")
		return l.dispatchErr
	}
	return l.link.Dispatching(ctx, id, fence)
}

func (l *lossyLink) Heartbeat(ctx context.Context, id string, fence int64) (bool, error) {
	l.mu.Lock()
	beats := l.beats
	l.mu.Unlock()
	if l.leaseLost && beats > 0 {
		l.log("heartbeat")
		return false, orch.ErrLeaseLost
	}
	return l.link.Heartbeat(ctx, id, fence)
}

func TestHostProvesNoSendWhenDispatchingAnswerIsLost(t *testing.T) {
	t.Parallel()
	l := &lossyLink{link: &link{}, dispatchErr: errors.New("connection reset")}
	w := registered(t, l, map[string]ports.CLIExecutor{"codex": &cli{l: l.link, digest: "x"}})
	w.Handle(context.Background(), envelope())
	got := kinds(l.link)
	if got[len(got)-1] != "receipt:no_send" || slices.Contains(got, "spawn") {
		t.Fatalf("lost ack answer must end in no_send without spawn: %v", got)
	}
}

func TestHostStillReportsResultAfterLeaseLost(t *testing.T) {
	t.Parallel()
	l := &lossyLink{link: &link{}, leaseLost: true}
	c := &slowCLI{delay: 700 * time.Millisecond}
	c.l, c.digest = l.link, "x"
	w := registered(t, l, map[string]ports.CLIExecutor{"codex": c})
	w.Handle(context.Background(), envelope())
	got := kinds(l.link)
	if got[len(got)-1] != "receipt:result" || !slices.Contains(got, "receipt:usage") {
		t.Fatalf("lease lost is not superseded: the result must still be reported: %v", got)
	}
}

type slowCLI struct {
	cli
	delay time.Duration
}

func (c *slowCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	select {
	case <-time.After(c.delay):
	case <-ctx.Done():
		return ports.TurnResult{}, ctx.Err()
	}
	return c.cli.Run(ctx, turn, events)
}

type fetcher map[string][]byte

func (f fetcher) Fetch(_ context.Context, url string, _ int64) ([]byte, error) {
	if b, ok := f[url]; ok {
		return b, nil
	}
	return nil, errors.New("404")
}

type capturingCLI struct {
	cli
	prepared  []ports.PreparedAttachment
	imageSeen bool
}

func (c *capturingCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.prepared = turn.Prepared
	for _, p := range turn.Prepared {
		if p.ImagePath != "" {
			if _, err := os.Stat(p.ImagePath); err == nil {
				c.imageSeen = true
			}
		}
	}
	return c.cli.Run(ctx, turn, events)
}

func TestHostFetchesAttachmentsForTheCLI(t *testing.T) {
	t.Parallel()
	l := &link{}
	c := &capturingCLI{}
	c.l, c.digest = l, "x"
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": c}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		Fetcher: fetcher{"u/img": []byte("\x89PNG"), "u/doc": []byte("текст документа")},
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Payload.Attachments = []ports.Attachment{
		{MediaID: "m1", Name: "a.png", MIME: "image/png", Kind: "image", MessageID: "msg", Status: "full", FetchURL: "u/img"},
		{MediaID: "m2", Name: "b.txt", MIME: "text/plain", Kind: "document", MessageID: "msg", Status: "partial", Reason: "первые 100 КБ", FetchURL: "u/doc"},
		{MediaID: "m3", Name: "c.zip", Kind: "document", MessageID: "msg", Status: "unsupported", Reason: "архив"},
		{MediaID: "m4", Name: "d.txt", Kind: "document", MessageID: "msg", Status: "full", FetchURL: "u/missing"},
	}
	w.Handle(context.Background(), env)
	p := c.prepared
	if len(p) != 4 || !c.imageSeen || p[1].DocumentText != "текст документа" {
		t.Fatalf("prepared: %+v image=%v", p, c.imageSeen)
	}
	for i, want := range []string{"изображение передано полностью", "передано частично — первые 100 КБ", "не передано — архив", "не удалось прочитать: не удалось получить содержимое"} {
		if !strings.Contains(p[i].Note, want) {
			t.Fatalf("note %d %q lacks %q", i, p[i].Note, want)
		}
	}
	if _, err := os.Stat(p[0].ImagePath); !os.IsNotExist(err) {
		t.Fatal("the fetched image is removed after the turn")
	}
}

// SM-40/41/42: an envelope naming another principal, credential version or
// host generation is refused before any CLI spawn, as no_send.
func TestHostRefusesEnvelopeOfAnotherBinding(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*ports.Envelope){
		"envelope_incompatible":       func(e *ports.Envelope) { e.PrincipalID = "" },
		"principal_not_accepted":      func(e *ports.Envelope) { e.PrincipalID = "h-claude" },
		"credential_version_mismatch": func(e *ports.Envelope) { e.CredentialVersion = "v0" },
		"host_generation_mismatch":    func(e *ports.Envelope) { e.HostGeneration = generation - 1 },
	} {
		l := &link{}
		env := envelope()
		mutate(&env)
		worker(t, l, &cli{l: l, digest: "x"}).Handle(context.Background(), env)
		got := kinds(l)
		if len(got) != 1 || got[0] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), name) {
			t.Fatalf("%s: calls %v receipts %v", name, got, l.receipts)
		}
	}
}

type safeExitDiagnostic struct{}

func (safeExitDiagnostic) Error() string { return "untrusted stderr-secret" }
func (safeExitDiagnostic) Safe() string  { return "process_exit_23" }

func TestWrappedSafeProcessExitReachesReceiptWithoutOutput(t *testing.T) {
	t.Parallel()
	for _, err := range []error{
		fmt.Errorf("adapter: %w", safeExitDiagnostic{}),
		errors.Join(errors.New("other stderr-secret"), fmt.Errorf("adapter: %w", safeExitDiagnostic{})),
	} {
		l := &link{}
		worker(t, l, &cli{l: l, digest: "x", err: err}).Handle(context.Background(), envelope())
		receipt := l.receipts[len(l.receipts)-1]
		if receipt.Kind != orch.ReceiptError {
			t.Fatalf("started process changed to no-send/retry: %s", receipt.Kind)
		}
		var body struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(receipt.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body.Code != "executor_error" || body.Message != "process_exit_23" || strings.Contains(string(receipt.Body), "secret") {
			t.Fatalf("safe diagnostic lost/leaked: %s", receipt.Body)
		}
	}
}

func TestAuthorityAndReconstructChecksPreventSpawn(t *testing.T) {
	cases := map[string]func(*ports.Envelope){
		"missing authority":         func(e *ports.Envelope) { e.Authority = nil },
		"wrong selected generation": func(e *ports.Envelope) { e.SelectedRoute.GrantGeneration++ },
		"forged manifest":           func(e *ports.Envelope) { e.Payload.ContextManifestDigest = "forged" },
		"forged revision":           func(e *ports.Envelope) { e.Payload.ContextRevisionID = "forged" },
		"native resume":             func(e *ports.Envelope) { e.Mode = ports.ModeResume },
		"native handle":             func(e *ports.Envelope) { e.Session = &ports.EnvelopeSession{NativeHandle: "snapshot"} },
		"delta":                     func(e *ports.Envelope) { e.Payload.ContextMode = "delta" },
		"want resume":               func(e *ports.Envelope) { e.Payload.WantResume = true },
		"unbounded timeout":         func(e *ports.Envelope) { e.Limits.TimeoutMS = 0 },
		"unsupported exact money":   func(e *ports.Envelope) { e.Authority.Bounds.Exact = true },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			l := &link{}
			w := worker(t, l, &cli{l: l, digest: "x"})
			e := envelope()
			mutate(&e)
			w.Handle(context.Background(), e)
			if slices.Contains(kinds(l), "spawn") {
				t.Fatal("spawned")
			}
			if got := kinds(l); len(got) != 1 || got[0] != "receipt:no_send" {
				t.Fatalf("calls %v", got)
			}
		})
	}
}

func TestMissingJournalFailsBeforeRegistration(t *testing.T) {
	w := hostworker.New(&link{}, hostworker.Config{}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); !errors.Is(err, hostworker.ErrJournalRequired) {
		t.Fatal(err)
	}
}

type changingCredential struct{ version string }

func (c *changingCredential) Version(context.Context, string) (string, error) { return c.version, nil }

func (*changingCredential) Home(context.Context, string) (string, error) {
	return "/synthetic-login-home", nil
}

type rotateOnFetch struct {
	credential *changingCredential
	l          *link
}

func (f rotateOnFetch) Fetch(context.Context, string, int64) ([]byte, error) {
	f.l.log("fetch")
	f.credential.version = "v2"
	return []byte("attachment"), nil
}

// Attachment bytes are fetched only after the dispatching ack (the owner
// re-checks admission of an acknowledged attempt); a credential rotated
// meanwhile still stops the turn before spawn with a no_send proof.
func TestCredentialRotationDuringAttachmentPreparationPreventsSpawn(t *testing.T) {
	l := &link{}
	credential := &changingCredential{version: "v1"}
	w := hostworker.New(l, hostworker.Config{HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": &cli{l: l, digest: "x"}}, Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credential, Fetcher: rotateOnFetch{credential, l}, Now: func() time.Time { return time.Unix(0, generation) }}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Payload.Attachments = []ports.Attachment{{MediaID: "m", Name: "text", Kind: "document", Status: "full", FetchURL: "fixture"}}
	w.Handle(context.Background(), env)
	calls := kinds(l)
	ack, fetch := slices.Index(calls, "dispatching"), slices.Index(calls, "fetch")
	if slices.Contains(calls, "spawn") || ack < 0 || fetch < ack {
		t.Fatalf("attachment fetched before ack or rotated credential spawned %v", calls)
	}
	if len(l.receipts) != 1 || !strings.Contains(string(l.receipts[0].Body), "credential_version_mismatch") {
		t.Fatalf("receipts %+v", l.receipts)
	}
}

type recordedToolServerFactory struct{ starts int }

func (f *recordedToolServerFactory) Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.ToolSession, error) {
	f.starts++
	return toolSessionStub{}, nil
}

func (credentials) Home(context.Context, string) (string, error) { return "/synthetic-login-home", nil }

// A refused native isolation guard stops a product-tools turn before any CLI
// spawns or any tool server starts; the proof is a no_send receipt with the
// safe code, and nothing is left behind in the login folder.
func TestNativeIsolationRefusalDoesNotSpawnOrStartTools(t *testing.T) {
	t.Parallel()
	base := &link{}
	l := &toolEnabledLink{link: base}
	servers := &recordedToolServerFactory{}
	executor := &cli{l: base, digest: "x"}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), ToolServers: servers,
		NativeTools: true, NativeToolGuard: refusingNativeGuard{},
		Executors:   map[string]ports.CLIExecutor{"codex": executor},
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Tools = producttools.Catalog
	w.Handle(context.Background(), env)
	if slices.Contains(kinds(base), "spawn") {
		t.Fatalf("guard refusal spawned CLI: calls=%v", kinds(base))
	}
	if servers.starts != 0 {
		t.Fatalf("guard refusal started the product tools server %d times", servers.starts)
	}
	if len(base.receipts) != 1 || base.receipts[0].Kind != orch.ReceiptNoSend {
		t.Fatalf("terminal receipt=%+v, want one no_send", base.receipts)
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(base.receipts[0].Body, &body); err != nil || body.Code != "native_isolation_unavailable" {
		t.Fatalf("terminal receipt code=%q (decode error %v), want native_isolation_unavailable", body.Code, err)
	}
}

type refusingNativeGuard struct{}

func (refusingNativeGuard) NativeProductToolsReady(context.Context) error {
	return errors.New("synthetic native isolation refusal")
}

type protectedResultCLI struct{ *cli }

func (c protectedResultCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	result, err := c.cli.Run(ctx, turn, events)
	result.RawText = "do not send confidential-example"
	return result, err
}

func TestComputerVariableResultSettlesWithoutLeakingOrLosingUsage(t *testing.T) {
	l := &link{}
	w := registered(t, l, map[string]ports.CLIExecutor{"codex": protectedResultCLI{&cli{l: l, digest: "x"}}})
	w.Protected = hostworker.ProtectedPatterns{"confidential-example"}
	w.Handle(t.Context(), envelope())
	used := false
	for _, r := range l.receipts {
		if strings.Contains(string(r.Body), "confidential-example") {
			t.Fatal("protected value left the host")
		}
		if r.Kind == orch.ReceiptUsage {
			used = true
		}
	}
	if !used || len(l.receipts) == 0 || l.receipts[len(l.receipts)-1].Kind != orch.ReceiptError {
		t.Fatal("attempt did not settle with usage")
	}
}
