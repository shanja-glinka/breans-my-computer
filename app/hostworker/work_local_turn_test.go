package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// localDigest is a well-formed digest for every digest field of a local start.
const localDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// renderDigest is the render digest of the preview the fake work core answers with.
func renderDigest() string { return workleasev1.Digest([]byte("render")) }

// localStart is one accepted local start of a Codex assistant turn. Its manifest names the four representative actions, and its native turn
// is the one the protected writer recorded. Its writer deadline is the one the ledger records.
func localStart(final func() (*workleasev1.ActionKey, string)) hostworker.LocalTurn {
	scope := workleasev1.WorkScope{OwnerID: "owner", WorkID: "work#原+1", ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1}
	participant := workleasev1.ParticipantGrant{ParticipantID: "participant#1", AgentID: "agent#1", AgentPolicyGeneration: 1, RoleRevision: "role#1", Executor: "codex", Model: "model", Effort: "high", ManifestDigest: localDigest}
	return hostworker.LocalTurn{
		Request: workleasev1.StartRequest{
			Attempt:     workleasev1.Attempt{Scope: scope, LeaseID: "lease#1", ExecutionRequestID: "request#原+1", RequestDigest: localDigest},
			Grant:       workleasev1.RouteGrant{Scope: scope, Route: workleasev1.RouteLocal, FirstCounter: 1, LastCounter: 1, Proof: "proof#1"},
			TurnID:      "turn#1",
			ItemID:      "item#1",
			InputID:     "input#1",
			WorkSeq:     1,
			Participant: participant,
			TokenCap:    1000,
			Payload:     &workleasev1.LocalInput{Text: "What is the code in the note?", Digest: localDigest},
			Manifest:    &workleasev1.ManifestV1{Scope: scope, Participant: participant, ToolNames: ports.AssistantToolNames(), RoleInstructions: "Answer from the Work.", Character: "Calm."},
		},
		Intent:     workleasev1.WriteIntent{InputID: "input#1", OperationID: "operation#1", WriterGeneration: 1, Deadline: time.Unix(0, generation).Add(30 * time.Minute), Digest: localDigest},
		Final:      final,
		NativeTurn: func() string { return "native#1" },
	}
}

// workLocalAuthority completes a local start the way Core's lease would: a core_work run on the owner's own computer, through the login
// the start names. The writer deadline is the bound of the run, so every bound the pipeline checks holds.
func workLocalAuthority(_ context.Context, _ workleasev1.StartRequest, env ports.Envelope, _ ports.PrincipalInfo) (ports.Envelope, error) {
	auth := envelope().Authority
	auth.Origin, auth.PersonalHostID, auth.PersonalWorkerGeneration = orch.OriginCoreWork.Scope(), "h", 1
	auth.RequesterID, auth.BudgetOwnerID = "owner", "owner"
	auth.Bounds.DurationMS = env.Limits.TimeoutMS
	route := orch.ProviderRoute{ConnectionID: "connection", ConnectionGeneration: 1, GrantID: "grant", GrantGeneration: 1, PolicyID: "policy", PolicyRevision: 1, CredentialOwnerID: "owner", CredentialGeneration: 1, PrincipalID: env.PrincipalID, CredentialVersion: env.CredentialVersion, Provider: "codex", AuthKind: "cli_login", Executor: env.Executor, Model: env.Model, CapabilityRevision: 1}
	auth.AllowedRoutes = []orch.ProviderRoute{route}
	env.Authority, env.SelectedRoute = auth, &route
	env.Payload.ContextRevisionID, env.Payload.ContextManifestDigest, env.Payload.ContextVisibilityEpoch = auth.ContextRevisionID, auth.ContextManifestDigest, auth.VisibilityEpoch
	return env, nil
}

// fakeWorkcore is the work core fake of a local assistant turn. It answers every call with an applied receipt of the same key, and a
// preview with the preview receipt a later say presents. It keeps the calls it was given.
type fakeWorkcore struct {
	mu    sync.Mutex
	calls []workconvv1.ActCall
	// lost names a tool whose answer is lost: the call is recorded and answered with an error, as a dropped socket would.
	lost string
}

// AssistantAct records one call and answers it as an applied action of the same key.
func (f *fakeWorkcore) AssistantAct(_ context.Context, c workconvv1.ActCall) (workconvv1.ActReceipt, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	lost := f.lost
	f.mu.Unlock()
	if lost != "" && c.Tool == lost {
		return workconvv1.ActReceipt{}, errors.New("work core answer lost")
	}
	key := workleasev1.ActionKey{WorkID: "work#原+1", ExecutionRequestID: c.ExecutionRequestID, NativeTurnID: c.NativeTurnID, CallID: c.CallID}
	receipt := workconvv1.ActReceipt{
		Header: wire.V1(), ActionKey: key, InputSetRevision: 1, InputSetDigest: workleasev1.Digest([]byte("set")),
		RequestDigest: workleasev1.Digest([]byte("request")), Outcome: "applied", ActionVersion: workconvv1.AssistantActionVersion,
	}
	if c.Tool == "preview" {
		p := &workconvv1.PreviewReceipt{
			Token: "token-1", ActionKey: key, InputSetRevision: 1, InputSetDigest: receipt.InputSetDigest,
			RenderDigest: renderDigest(), PolicyVersion: "policy-1", RightGeneration: 1, WriterGeneration: 1,
		}
		digest, err := p.PolicyDigest()
		if err != nil {
			return workconvv1.ActReceipt{}, err
		}
		p.Digest = digest
		receipt.Preview = p
	}
	return receipt, nil
}

// received returns the calls the work core fake was given, in order.
func (f *fakeWorkcore) received() []workconvv1.ActCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workconvv1.ActCall(nil), f.calls...)
}

type assistantCallback = func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error)

// assistantFactory is the fake of the assistant tool server. It keeps the callback of the attempt, which the provider fake calls the way the
// CLI calls the loopback server.
type assistantFactory struct {
	mu       sync.Mutex
	callback assistantCallback
}

// StartAssistant keeps the callback and returns a session with a well-formed loopback address.
func (f *assistantFactory) StartAssistant(_ context.Context, _ []string, call assistantCallback) (ports.ToolSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callback = call
	return assistantSession{}, nil
}

// current returns the callback the attempt was started with.
func (f *assistantFactory) current() assistantCallback {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.callback
}

var _ ports.AssistantToolServerFactory = (*assistantFactory)(nil)

// assistantSession is the endpoint of the fake server. The fake provider does not dial it, so its address only has to be well formed.
type assistantSession struct{}

// Address returns a well-formed loopback endpoint.
func (assistantSession) Address() string { return "http://127.0.0.1:1/mcp" }

// Token returns a non-empty token.
func (assistantSession) Token() string { return "token-fake" }

// Close does nothing: the fake holds no listener.
func (assistantSession) Close() error { return nil }

// assistantWiring is the assistant side of one local worker: the fake server, the work core fake, the relay between them and the finals the
// relay records. Answers keeps every result the callback gave the provider, and errs the error it returned with it.
type assistantWiring struct {
	factory *assistantFactory
	core    *fakeWorkcore
	relay   *hostworker.LocalAssistantActs
	finals  *hostworker.LocalFinals
	mu      sync.Mutex
	answers []ports.AssistantToolResult
	errs    []error
}

// newAssistantWiring builds the fakes and the relay that connects them, with the finals the relay records.
func newAssistantWiring(t *testing.T) *assistantWiring {
	t.Helper()
	core := &fakeWorkcore{}
	finals := hostworker.NewLocalFinals()
	relay, err := hostworker.NewLocalAssistantActs(core, finals)
	if err != nil {
		t.Fatal(err)
	}
	return &assistantWiring{factory: &assistantFactory{}, core: core, relay: relay, finals: finals}
}

// record keeps one answer the callback gave the provider.
func (w *assistantWiring) record(result ports.AssistantToolResult, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answers = append(w.answers, result)
	w.errs = append(w.errs, err)
}

// assistantStep is one call the provider makes through an assistant tool, with its arguments as JSON text.
type assistantStep struct {
	tool string
	args string
}

// localCLI is the provider fake of a local assistant turn. It makes the calls of its script through the callback the host gave it, and
// ends with a result, or waits until its context ends when block is set.
type localCLI struct {
	*cli
	wiring *assistantWiring
	script []assistantStep
	block  bool
}

// Run checks the assistant transport the host gave the turn, makes the scripted calls and ends with its usage.
func (c localCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.l.log("spawn")
	if err := ports.ValidateAssistantTransport(turn); err != nil {
		return ports.TurnResult{}, err
	}
	events <- ports.TurnEvent{Type: "turn.started"}
	callback := c.wiring.factory.current()
	for i, step := range c.script {
		result, err := callback(ctx, ports.AssistantToolCall{CallID: fmt.Sprintf("mcp-%d", i+1), Tool: step.tool, Arguments: json.RawMessage(step.args)})
		c.wiring.record(result, err)
	}
	if c.block {
		<-ctx.Done()
		return ports.TurnResult{}, ctx.Err()
	}
	return ports.TurnResult{Output: []byte("{}"), Usage: &orch.Usage{Scope: orch.UsageTurnDelta, SeriesID: "series#1", InputTokens: 7, OutputTokens: 3, Complete: true}}, nil
}

// workLocalWorker registers a host whose local starts run the provider fake, with the assistant factory and the relay given.
func workLocalWorker(t *testing.T, l *link, j *memoryJournal, provider ports.CLIExecutor, factory ports.AssistantToolServerFactory, relay *hostworker.LocalAssistantActs) *hostworker.Worker {
	t.Helper()
	caller, participants := &participantCaller{l: l}, &participantFactory{l: l}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: j, Executors: map[string]ports.CLIExecutor{"codex": provider},
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		Work:                  &hostworker.WorkHost{ProbeRoot: t.TempDir()},
		WorkCore:              func() hostworker.WorkCoreState { return hostworker.WorkCoreState{Enabled: true, Live: true} },
		WorkParticipantCaller: caller, WorkParticipantTools: participants,
		AssistantTools: factory,
		LocalAssistant: relay,
		LocalAuthority: workLocalAuthority,
	}, slog.New(slog.DiscardHandler))
	w.Probe(t.Context())
	if err := w.Register(t.Context()); err != nil {
		t.Fatal(err)
	}
	return w
}

// hasKind reports whether a call the fake Orchestrator link recorded starts with prefix.
func hasKind(calls []string, prefix string) bool {
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// Without the authority of its lease a local start is refused by the pipeline: it ends Failed and no provider or Orchestrator call
// follows the registration.
func TestLocalTurnWithoutSignedAuthorityFailsBeforeTheExecutor(t *testing.T) {
	t.Parallel()
	l := &link{}
	w := registered(t, l, map[string]ports.CLIExecutor{"codex": &cli{l: l, digest: "x"}})
	before := kinds(l)
	term, err := w.RunLocalTurn(t.Context(), localStart(nil))
	if err != nil {
		t.Fatal(err)
	}
	if term.EndState != workleasev1.Failed {
		t.Fatalf("terminal %+v", term)
	}
	if after := kinds(l); len(after) != len(before) {
		t.Fatalf("refused local start reached the link or the executor: %v", after[len(before):])
	}
}

// A cancel of a running local attempt ends it Stopped, and nothing is sent to the Orchestrator for the attempt.
func TestLocalTurnCancelledWhileRunningEndsStopped(t *testing.T) {
	t.Parallel()
	l := &link{}
	wiring := newAssistantWiring(t)
	provider := localCLI{cli: &cli{l: l, digest: "d1"}, wiring: wiring, block: true}
	w := workLocalWorker(t, l, journal(t), provider, wiring.factory, wiring.relay)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type outcome struct {
		term workleasev1.LocalTerminalV1
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		term, err := w.RunLocalTurn(ctx, localStart(nil))
		done <- outcome{term, err}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !hasKind(kinds(l), "spawn") {
		if time.Now().After(deadline) {
			t.Fatal("the provider run never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case out := <-done:
		if out.err != nil || out.term.EndState != workleasev1.Stopped {
			t.Fatalf("terminal %+v err %v", out.term, out.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled local attempt did not end")
	}
	if calls := kinds(l); hasKind(calls, "heartbeat") || hasKind(calls, "dispatching") || hasKind(calls, "receipt:") {
		t.Fatalf("calls %v", calls)
	}
}
