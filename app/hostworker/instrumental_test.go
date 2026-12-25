package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// taskLink records the host protocol of one instrumental attempt.
type taskLink struct {
	mu       sync.Mutex
	receipts []orch.Receipt
	failNext int
}

func (*taskLink) Register(_ context.Context, r ports.HostRegistration) (result ports.RegistrationResult, lease, poll time.Duration, err error) {
	result.Generation = r.Generation
	for _, p := range r.Principals {
		result.Bindings = append(result.Bindings, ports.BindingResult{ID: p.ID, Status: ports.BindingAccepted})
	}
	return result, time.Second, time.Second, nil
}

func (*taskLink) Poll(context.Context) (ports.Envelope, bool, error) {
	return ports.Envelope{}, false, nil
}

func (*taskLink) Heartbeat(context.Context, string, int64) (bool, error) { return false, nil }

func (*taskLink) Dispatching(context.Context, string, int64) error { return nil }

func (*taskLink) PollCommands(context.Context) ([]ports.HostCommand, error) { return nil, nil }

func (*taskLink) UpdateCommand(context.Context, string, ports.HostCommandUpdate) error { return nil }

func (l *taskLink) Receipts(_ context.Context, _ string, r []orch.Receipt) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failNext > 0 {
		l.failNext--
		return errors.New("temporary receipt delivery failure")
	}
	l.receipts = append(l.receipts, r...)
	return nil
}

func (l *taskLink) kinds() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.receipts))
	for _, r := range l.receipts {
		out = append(out, string(r.Kind)+":"+string(r.Body))
	}
	return out
}

// taskJournal accepts every attempt once and keeps nothing pending.
type taskJournal struct{}

func (taskJournal) Begin(context.Context, string, int64) (bool, error) { return true, nil }
func (taskJournal) Dispatch(context.Context, string, int64) error      { return nil }
func (taskJournal) Recover(context.Context) error                      { return nil }
func (taskJournal) Put(context.Context, orch.Receipt) error            { return nil }
func (taskJournal) Pending(context.Context) ([]orch.Receipt, error)    { return nil, nil }
func (taskJournal) Ack(context.Context, orch.Receipt) error            { return nil }

// usageFailureJournal rejects the first durable usage write and remembers
// attempt starts so a duplicate envelope can only replay, never execute again.
type usageFailureJournal struct {
	taskJournal
	mu          sync.Mutex
	started     bool
	putKinds    []orch.ReceiptKind
	pending     []orch.Receipt
	sealCalls   int
	usagePutErr error
}

func (j *usageFailureJournal) Begin(context.Context, string, int64) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.started {
		return false, nil
	}
	j.started = true
	return true, nil
}

func (j *usageFailureJournal) Put(_ context.Context, r orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.putKinds = append(j.putKinds, r.Kind)
	if r.Kind == orch.ReceiptUsage && j.usagePutErr != nil {
		return j.usagePutErr
	}
	j.pending = append(j.pending, r)
	return nil
}

func (j *usageFailureJournal) Pending(context.Context) ([]orch.Receipt, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]orch.Receipt(nil), j.pending...), nil
}

func (j *usageFailureJournal) Ack(_ context.Context, receipt orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i, pending := range j.pending {
		if pending.AttemptID == receipt.AttemptID && pending.Seq == receipt.Seq {
			j.pending = append(j.pending[:i], j.pending[i+1:]...)
			break
		}
	}
	return nil
}

func (j *usageFailureJournal) SealTaskWait(context.Context, string, int64, instrumental.StopProof) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.sealCalls++
	return nil
}

// replayJournal keeps receipt writes until acknowledged, matching the durable
// journal boundary for a temporarily unavailable host link.
type replayJournal struct {
	taskJournal
	mu      sync.Mutex
	started bool
	pending []orch.Receipt
}

func (j *replayJournal) Begin(context.Context, string, int64) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.started {
		return false, nil
	}
	j.started = true
	return true, nil
}

func (j *replayJournal) Put(_ context.Context, receipt orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pending = append(j.pending, receipt)
	return nil
}

func (j *replayJournal) Pending(context.Context) ([]orch.Receipt, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]orch.Receipt(nil), j.pending...), nil
}

func (j *replayJournal) Ack(_ context.Context, receipt orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i, pending := range j.pending {
		if pending.AttemptID == receipt.AttemptID && pending.Seq == receipt.Seq {
			j.pending = append(j.pending[:i], j.pending[i+1:]...)
			break
		}
	}
	return nil
}

// modelCLI is the selected executor; it records every model turn it runs.
type modelCLI struct {
	mu    sync.Mutex
	turns []ports.Turn
}

func (*modelCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "fixture"}, nil
}

func (c *modelCLI) Run(_ context.Context, turn ports.Turn, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	c.turns = append(c.turns, turn)
	c.mu.Unlock()
	return ports.TurnResult{RawText: "reply", Usage: &orch.Usage{Scope: orch.UsageTurnDelta, Model: turn.Model, InputTokens: 12, OutputTokens: 3, Complete: true}}, nil
}

// modelTask is the instrumental executor's model path: one call per attempt,
// its reply and usage returned with the pending revision.
type modelTask struct {
	calls        int
	continuation string
	output       json.RawMessage
}

func (*modelTask) RuntimeSupported(context.Context, string) bool { return true }

func (*modelTask) ExecuteInstrumental(context.Context, ports.Envelope) (ports.TurnResult, error) {
	return ports.TurnResult{}, ports.ErrNotStarted
}

func (x *modelTask) ExecuteInstrumentalModel(ctx context.Context, _ ports.Envelope, call func(context.Context, string) (ports.TurnResult, error)) (ports.TurnResult, error) {
	x.calls++
	out, err := call(ctx, `{"intent":"summarize"}`)
	if err != nil {
		return ports.TurnResult{Usage: out.Usage}, err
	}
	output := x.output
	if len(output) == 0 {
		output = json.RawMessage(`{"state":"result_pending"}`)
	}
	return ports.TurnResult{Output: output, Continuation: x.continuation, Usage: out.Usage}, nil
}

const taskGeneration = int64(1_700_000_000_000_000_000)

func taskWorker(t *testing.T, provider, auth string) (*hostworker.Worker, *taskLink, *modelCLI, *modelTask, ports.Envelope) {
	return taskWorkerWithJournal(t, provider, auth, taskJournal{})
}

func taskWorkerWithJournal(t *testing.T, provider, auth string, journal ports.ReceiptJournal) (*hostworker.Worker, *taskLink, *modelCLI, *modelTask, ports.Envelope) {
	t.Helper()
	l, cli, executor := &taskLink{}, &modelCLI{}, &modelTask{}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal, Executors: map[string]ports.CLIExecutor{"codex": cli}, Instrumental: executor, Backoff: time.Millisecond,
		Principals: []ports.PrincipalInfo{{ID: "h-task", Provider: provider, AuthMode: auth, CredentialVersion: "v1", Executors: []string{"codex"}}},
		Now:        func() time.Time { return time.Unix(0, taskGeneration) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	route := orch.ProviderRoute{ConnectionID: "connection", ConnectionGeneration: 1, GrantID: "grant", GrantGeneration: 1, PolicyID: "policy", PolicyRevision: 1, CredentialOwnerID: "owner", CredentialGeneration: 1, PrincipalID: "h-task", CredentialVersion: "v1", Provider: provider, AuthKind: auth, Executor: "codex", Model: models.TestLuna, CapabilityRevision: 1}
	authority := &orch.ProviderAuthority{Origin: "task", ContainerID: "project", IntentID: "task", SubjectID: "owner", RequesterID: "owner", BudgetOwnerID: "owner", AgentID: "instrumental:task", BehaviorVersion: 1, FundingPlanID: "plan", FundingRevision: 1, RootOperationID: "task", WorkClass: "task", ContextRevisionID: "task", ContextManifestDigest: "sha256:definition", VisibilityEpoch: 1, Bounds: orch.ProviderBounds{InputTokens: 1000, OutputTokens: 1000, MaxInputBytes: 1 << 20, DurationMS: 30000}, AllowedRoutes: []orch.ProviderRoute{route}}
	env := ports.Envelope{
		Mode: ports.ModeStart, Model: models.TestLuna, Authority: authority, SelectedRoute: &route, Payload: ports.Payload{ContextMode: "reconstruct", ContextRevisionID: "task", ContextManifestDigest: "sha256:definition", ContextVisibilityEpoch: 1, ContextInputBytes: 1}, Limits: ports.Limits{TimeoutMS: 30000},
		AttemptID: "a1", JobID: "j1", Fence: 1, Executor: "codex", Tools: "none", SpecDigest: []byte("sha256:definition"), LeaseTTL: time.Second,
		PrincipalID: "h-task", CredentialVersion: "v1", HostGeneration: taskGeneration,
		Permit: ports.Permit{AttemptID: "a1", SpecDigest: []byte("sha256:definition"), ReservationKey: "task:task"},
	}
	return w, l, cli, executor, env
}

// The fake/fake principal performs exactly one model turn for the attempt and
// reports its usage before the pending result, so both ledgers settle it.
func TestHostTaskModelCallRunsOnceAndReportsUsage(t *testing.T) {
	t.Parallel()
	w, l, cli, executor, env := taskWorker(t, "fake", "fake")
	w.Handle(context.Background(), env)
	got := l.kinds()
	if executor.calls != 1 || len(cli.turns) != 1 || len(got) != 2 || !strings.HasPrefix(got[0], "usage:") || !strings.Contains(got[0], `"inputTokens":12`) || !strings.HasPrefix(got[1], "result:") {
		t.Fatalf("model call %d turns %d receipts %v", executor.calls, len(cli.turns), got)
	}
	turn := cli.turns[0]
	if turn.UserPrompt != `{"intent":"summarize"}` || turn.SystemPrompt == "" || turn.Model != models.TestLuna || turn.CredentialHome != "" || turn.Workdir == "" {
		t.Fatalf("model turn %+v", turn)
	}
}

// PC-Q06: a cli_login principal never runs the task model call; the attempt
// is a proven no-send and no provider CLI starts.
func TestHostTaskModelCallRefusesCLILoginPrincipal(t *testing.T) {
	t.Parallel()
	w, l, cli, executor, env := taskWorker(t, "codex", "cli_login")
	w.Handle(context.Background(), env)
	got := l.kinds()
	if executor.calls != 1 || len(cli.turns) != 0 || len(got) != 1 || !strings.HasPrefix(got[0], "no_send:") || !strings.Contains(got[0], "task_not_started") {
		t.Fatalf("cli_login task model call: turns %d receipts %v", len(cli.turns), got)
	}
}

func TestHostTaskUsagePersistenceFailureDoesNotSealWaitOrRepeatExecutor(t *testing.T) {
	t.Parallel()
	journal := &usageFailureJournal{usagePutErr: errors.New("usage journal unavailable")}
	w, link, cli, executor, env := taskWorkerWithJournal(t, "fake", "fake", journal)
	executor.continuation = "waiting_children"
	executor.output = json.RawMessage(`{}`)

	w.Handle(context.Background(), env)
	// A duplicate delivery must see the durable dispatch fence and replay only;
	// the model call cannot be repeated after its usage could not be recorded.
	w.Handle(context.Background(), env)

	if executor.calls != 1 || len(cli.turns) != 1 {
		t.Fatalf("usage persistence failure repeated executor: task calls=%d model turns=%d", executor.calls, len(cli.turns))
	}
	journal.mu.Lock()
	defer journal.mu.Unlock()
	if !slices.Equal(journal.putKinds, []orch.ReceiptKind{orch.ReceiptUsage}) {
		t.Fatalf("receipt writes after failed usage persistence: %v", journal.putKinds)
	}
	if journal.sealCalls != 0 {
		t.Fatalf("task wait sealed %d times after usage persistence failed", journal.sealCalls)
	}
	if len(journal.pending) != 0 || len(link.kinds()) != 0 {
		t.Fatalf("failed usage produced terminal or delivered receipts: pending=%v delivered=%v", journal.pending, link.kinds())
	}
}

func TestHostTaskNetworkReceiptFailureRemainsReplayableWithoutExecutorRepeat(t *testing.T) {
	t.Parallel()
	journal := &replayJournal{}
	w, link, cli, executor, env := taskWorkerWithJournal(t, "fake", "fake", journal)
	link.failNext = 1 // the durable usage write succeeds; only delivery is transient

	w.Handle(context.Background(), env)
	if executor.calls != 1 || len(cli.turns) != 1 {
		t.Fatalf("initial task calls=%d model turns=%d", executor.calls, len(cli.turns))
	}
	if got := link.kinds(); len(got) != 1 || !strings.HasPrefix(got[0], "result:") {
		t.Fatalf("unexpected initial delivery after usage receipt outage: %v", got)
	}
	if err := w.Replay(context.Background()); err != nil {
		t.Fatalf("replay retained usage receipt: %v", err)
	}
	if executor.calls != 1 || len(cli.turns) != 1 {
		t.Fatalf("receipt replay repeated task execution: calls=%d model turns=%d", executor.calls, len(cli.turns))
	}
	if got := link.kinds(); len(got) != 2 || !strings.HasPrefix(got[1], "usage:") {
		t.Fatalf("usage receipt not delivered on replay: %v", got)
	}
	if pending, _ := journal.Pending(context.Background()); len(pending) != 0 {
		t.Fatalf("acknowledged replay receipts remain pending: %v", pending)
	}
}
