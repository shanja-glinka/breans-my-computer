package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// protectedClaim builds the arguments Orchestrator's claim hands a protected input: the inbox command ID, the permit fence, the
// Messenger input ID and a frozen basis with its digest.
func protectedClaim(t *testing.T, inboxID string, fence int64) loopv1.InputArgs {
	t.Helper()
	m := toolsManifest("prompt", "codex")
	basis := &loopv1.Basis{}
	return loopv1.InputArgs{
		StrictOrder: true,
		SessionKey:  "s1", ConversationID: "conv-s1", AgentID: "agent", AgentName: "Сорока",
		Manifest:      m,
		Input:         loopv1.Input{CommandID: "messenger-input", Kind: loopv1.KindMessage, Seq: 1, Text: "text", Basis: basis},
		ExpiresAt:     time.Now().Add(time.Minute),
		Basis:         basis,
		HostCommandID: inboxID,
		Fence:         fence,
	}
}

// unexpectedHandler fails the test when the router sends a loop command anywhere but the loops.
type unexpectedHandler struct{ t *testing.T }

// Handle reports the misrouted command.
func (h unexpectedHandler) Handle(_ context.Context, cmd ports.HostCommand, _ func(ports.HostCommandUpdate)) {
	h.t.Errorf("command %s reached the default handler", cmd.Kind)
}

// launched counts the agent processes the loops started.
func launched(f *loopFixture) int {
	f.launcher.mu.Lock()
	defer f.launcher.mu.Unlock()
	return len(f.launcher.servers)
}

// expectRefusal sends one command through the host router and checks that it is refused with reason and that no agent process starts.
func expectRefusal(t *testing.T, f *loopFixture, cmd ports.HostCommand, reason string) {
	t.Helper()
	var updates []ports.HostCommandUpdate
	router := CommandRouter{Loops: f.loops, Default: unexpectedHandler{t: t}}
	router.Handle(context.Background(), cmd, func(u ports.HostCommandUpdate) { updates = append(updates, u) })
	if len(updates) != 1 || updates[0].State != ports.CommandFailed || updates[0].Reason != reason {
		t.Fatalf("%s: updates %+v, want one failure %q", cmd.Kind, updates, reason)
	}
	if n := launched(f); n != 0 {
		t.Fatalf("%s: %d agent processes started for a refused input", cmd.Kind, n)
	}
}

func TestHandlesLoopCoversProtectedKinds(t *testing.T) {
	for _, kind := range []string{loopv1.CommandInputTools, loopv1.CommandInputAssignment, loopv1.CommandInterrupt} {
		if !HandlesLoop(kind) {
			t.Errorf("%s is not routed to the loops", kind)
		}
	}
	if HandlesLoop("loop_unknown") {
		t.Error("an unknown kind is routed to the loops")
	}
}

// TestProtectedClaimReachesTheHostAndIsRefusedBeforeAnyCLIIO covers hosts without a barrier transport.
func TestProtectedClaimReachesTheHostAndIsRefusedBeforeAnyCLIIO(t *testing.T) {
	f := newLoopFixtureWith(t, "", 0, nil, func(cfg *AssistantLoopsConfig) { cfg.WriteFence = nil })
	raw, err := json.Marshal(protectedClaim(t, "inbox-1", 7))
	if err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, f, ports.HostCommand{ID: "inbox-1", Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, loopWriteBarrierUnavailable)
}

type fakeBarrier struct {
	fakeLoopLink
	muWrite              sync.Mutex
	writes               []loopv1.WriteRequest
	traces               []string
	delay                time.Duration
	ttl                  int64
	refusal              string
	completionRefusal    string
	loseThreadCompletion int
	threadOpen           bool
	basisRefusal         string
	basisFailures        int
	basisChecks          []loopv1.WriteRequest
}

func (b *fakeBarrier) Write(ctx context.Context, req loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	if req.Operation == loopv1.WriteBasisCheck {
		return b.answerBasis(req)
	}
	b.muWrite.Lock()
	b.writes = append(b.writes, req)
	b.traces = append(b.traces, traceParent(ctx))
	lose := req.Outcome != "" && req.Operation == loopv1.WriteThreadStart && b.loseThreadCompletion > 0
	busy := req.Outcome == "" && req.Operation == loopv1.WriteTurnStart && b.threadOpen
	if lose {
		b.loseThreadCompletion--
	} else if req.Operation == loopv1.WriteThreadStart && b.refusal == "" {
		b.threadOpen = req.Outcome == ""
	}
	b.muWrite.Unlock()
	if err := req.Validate(); err != nil {
		return loopv1.WriteResponse{}, err
	}
	res := loopv1.WriteResponse{Header: wire.V1(), WriteNo: req.WriteNo, Nonce: req.Nonce}
	if lose {
		return loopv1.WriteResponse{}, errors.New("thread completion reply lost")
	}
	switch {
	case req.Outcome != "" && b.completionRefusal != "":
		res.Verdict, res.Reason = loopv1.WriteRefused, b.completionRefusal
	case req.Outcome != "":
		res.Verdict, res.Outcome = loopv1.WriteRecorded, req.Outcome
	case busy:
		res.Verdict, res.Reason = loopv1.WriteRefused, "conflict"
	case b.refusal != "":
		res.Verdict, res.Reason = loopv1.WriteRefused, b.refusal
	default:
		if b.delay != 0 {
			time.Sleep(b.delay)
		}
		res.Verdict, res.TTLMs = loopv1.WriteAllowed, b.ttl
	}
	return res, nil
}

// answerBasis serves basis checks apart from the recorded writes: a check reserves nothing, so the tests count it on its own.
func (b *fakeBarrier) answerBasis(req loopv1.WriteRequest) (loopv1.WriteResponse, error) {
	b.muWrite.Lock()
	b.basisChecks = append(b.basisChecks, req)
	fail := b.basisFailures > 0
	if fail {
		b.basisFailures--
	}
	refusal := b.basisRefusal
	b.muWrite.Unlock()
	if err := req.Validate(); err != nil {
		return loopv1.WriteResponse{}, err
	}
	if fail {
		return loopv1.WriteResponse{}, errors.New("basis check lost")
	}
	if refusal != "" {
		return loopv1.WriteResponse{Header: wire.V1(), Verdict: loopv1.WriteRefused, Reason: refusal, WriteNo: req.WriteNo, Nonce: req.Nonce}, nil
	}
	return loopv1.WriteResponse{Header: wire.V1(), Verdict: loopv1.WriteCurrent, WriteNo: req.WriteNo, Nonce: req.Nonce}, nil
}

func (b *fakeBarrier) Read(_ context.Context, req loopv1.ReadRequest) (toolv1.Response, error) {
	if err := req.Validate(); err != nil {
		return toolv1.Response{}, err
	}
	return toolv1.Response{Result: toolv1.Result{Data: []byte(req.Call.CallID), MIME: "text/plain", Representation: "content"}}, nil
}

type guardedServer struct{ *fakeAgentServer }

func (s guardedServer) SupportsProtectedWrites() bool { return true }

func (s guardedServer) ReadInputHistory(ctx context.Context, id, _ string) ([]ports.ThreadUserMessage, error) {
	return s.UserMessages(ctx, id)
}

func fakeGuardedWrite(ctx context.Context, operation string) error {
	g, ok := ctx.(interface {
		LoopWrite(string, int, func(time.Time) (int, error)) error
	})
	if !ok {
		return errors.New("missing write barrier")
	}
	return g.LoopWrite(operation, 1, func(deadline time.Time) (int, error) {
		if !time.Now().Before(deadline) {
			return 0, context.DeadlineExceeded
		}
		return 1, nil
	})
}

func (s guardedServer) StartThread(ctx context.Context, spec ports.ThreadSpec) (string, error) {
	if err := fakeGuardedWrite(ctx, loopv1.WriteThreadStart); err != nil {
		return "", err
	}
	return s.fakeAgentServer.StartThread(ctx, spec)
}

func (s guardedServer) StartTurn(ctx context.Context, thread string, in ports.TurnInput) (string, error) {
	s.mu.Lock()
	missing, answers := thread == s.missing, s.missingAnswers
	s.mu.Unlock()
	if missing && !answers {
		return "", ports.ErrThreadNotFound
	}
	if err := fakeGuardedWrite(ctx, loopv1.WriteTurnStart); err != nil {
		return "", err
	}
	if missing {
		return "", ports.ErrThreadNotFound
	}
	return s.fakeAgentServer.StartTurn(ctx, thread, in)
}

type guardedLauncher struct{ server guardedServer }

func (l guardedLauncher) Launch(_ context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	l.server.tools = spec.ToolCalls
	return l.server, nil
}

func startProtectedLoops(t *testing.T, root string, link *fakeBarrier, srv guardedServer, report *loopReports) (loops *AssistantLoops, closeLoops func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	loops = NewAssistantLoops(AssistantLoopsConfig{
		Launcher: guardedLauncher{server: srv}, Link: link, Report: report.report, Root: root,
		Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{}, nil, nil
		},
		WriteFence: func(string) bool { return true }, Log: slog.New(slog.DiscardHandler),
	})
	if err := loops.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	closeLoops = sync.OnceFunc(func() { cancel(); _ = loops.Close() })
	t.Cleanup(closeLoops)
	return loops, closeLoops
}

func sendProtectedClaim(t *testing.T, loops *AssistantLoops, a loopv1.InputArgs, kind string) {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	router := CommandRouter{Loops: loops, Default: unexpectedHandler{t: t}}
	router.Handle(t.Context(), ports.HostCommand{ID: a.HostCommandID, Kind: kind, PrincipalID: "p", Args: raw}, func(update ports.HostCommandUpdate) {
		t.Errorf("claim %s rejected: %+v", a.HostCommandID, update)
	})
}

func TestProtectedClaimKeepsBothIDsAndFenceThroughBarrierAndReport(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-1", 7)
	a.Trace = loopArgs("s1", "x", 1, "").Trace
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "protected delivery", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
	got := reports.last(a.HostCommandID)
	if got.TurnID == "" || got.FirstOfTurn != a.Input.CommandID || reports.last(a.Input.CommandID).Status != "" {
		t.Fatalf("reported route/turn = %+v", got)
	}
	barrier.muWrite.Lock()
	writes, traces := slices.Clone(barrier.writes), slices.Clone(barrier.traces)
	barrier.muWrite.Unlock()
	if len(writes) != 4 {
		t.Fatalf("writes = %+v", writes)
	}
	for i, w := range writes {
		if w.CommandID != a.Input.CommandID || w.HostCommandID != a.HostCommandID || w.Fence != a.Fence ||
			w.ManifestDigest != a.Manifest.Digest || w.Basis == nil || w.WriteNo != int64(i/2+1) || w.Nonce == "" ||
			!strings.HasPrefix(traces[i], a.Trace[:35]) {
			t.Fatalf("write %d = %+v, trace = %q", i, w, traces[i])
		}
	}
	for i, operation := range []string{loopv1.WriteThreadStart, loopv1.WriteTurnStart} {
		if first, last := writes[i*2], writes[i*2+1]; first.Operation != operation || last.Operation != operation ||
			first.Nonce != last.Nonce || first.Outcome != "" || last.Outcome != loopv1.WriteWritten {
			t.Fatalf("write identity/outcome = %+v", writes)
		}
	}
}

func TestProtectedReadUsesProviderCallIDAndFrozenCatalogue(t *testing.T) {
	barrier := &fakeBarrier{ttl: 1000}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-tools", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "tools input delivered", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
	r := reports.last(a.HostCommandID)
	call := ports.ToolCall{Tool: loopv1.ToolReadMessage, ThreadID: r.ThreadID, TurnID: r.TurnID, CallID: "cli-call-18", Arguments: json.RawMessage(`{"messageId":"m","revision":1}`)}
	eventually(t, "tool call bound to delivered input", func() bool {
		result := loops.toolCall(t.Context(), call)
		return result.Success && strings.Contains(result.Text, `"content":"cli-call-18"`)
	})
	call.CallID = ""
	if result := loops.toolCall(t.Context(), call); result.Success {
		t.Fatal("text read without a provider call ID succeeded")
	}
}

func TestChatHelperIsEphemeralBeforeAnyRoleToolsAreAdded(t *testing.T) {
	w := Worker{cfg: Config{StateRoot: t.TempDir()}}
	env := ports.Envelope{AttemptID: "child", Payload: ports.Payload{
		LoopParent: &orchv1.LoopParent{TaskID: "task", ActionKey: "thread:turn:call", CallID: "call"},
		UserPrompt: "public search only",
	}}
	turn, err := w.turn(env)
	if err != nil || !turn.NoSessionPersistence() || turn.Mode != ports.TurnStart || turn.PersonalRoleMCPAddress != "" {
		t.Fatalf("fresh role-less helper = %+v, %v", turn, err)
	}
}

func TestProtectedPromptIsNotSentAfterDelayedAdmission(t *testing.T) {
	barrier := &fakeBarrier{ttl: 5, delay: 25 * time.Millisecond}
	server := guardedServer{newFakeAgentServer()}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops, _ := startProtectedLoops(t, t.TempDir(), barrier, server, reports)
	a := protectedClaim(t, "inbox-ttl", 7)
	sendProtectedClaim(t, loops, a, loopv1.CommandInputTools)
	eventually(t, "expired lease", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusUndelivered })
	if got := server.history(); len(got) != 0 {
		t.Fatalf("expired prompt still reached CLI: %v", got)
	}
}

func TestProtectedGivenClearThenNextDoesNotReplayOldPrompt(t *testing.T) {
	root := t.TempDir()
	barrier := &fakeBarrier{ttl: 1500}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	old := guardedServer{newFakeAgentServer()}
	first, crash := startProtectedLoops(t, root, barrier, old, reports)
	a := protectedClaim(t, "inbox-a", 7)
	sendProtectedClaim(t, first, a, loopv1.CommandInputTools)
	eventually(t, "A was given durably", func() bool { return reports.last(a.HostCommandID).Status == loopv1.StatusDelivered })
	crash()
	current := guardedServer{newFakeAgentServer()}
	restarted, _ := startProtectedLoops(t, root, barrier, current, reports)
	b := protectedClaim(t, "inbox-b", 8)
	b.Input.Seq, b.Input.CommandID, b.Input.Bootstrap = 2, "message-b", "current bootstrap"
	b.Basis.BindingGeneration = 1
	b.Manifest.BindingGeneration, b.Manifest.SystemPrompt = 1, "current prompt"
	digest, err := b.Manifest.ComputeDigest()
	if err != nil {
		t.Fatal(err)
	}
	b.Manifest.Digest = digest
	sendProtectedClaim(t, restarted, b, loopv1.CommandInputTools)
	eventually(t, "A settled and B delivered", func() bool {
		return reports.last(a.HostCommandID).Status == loopv1.StatusOutcomeUnknown && reports.last(b.HostCommandID).Status == loopv1.StatusDelivered
	})
	sendProtectedClaim(t, restarted, b, loopv1.CommandInputTools)
	eventually(t, "B remains the only turn", func() bool { return current.turnCount() == 1 })
	if got := current.history(); len(got) != 2 || got[0] != "start_thread:current prompt" || !strings.HasPrefix(got[1], fmt.Sprintf("start_turn:%s:", b.Input.CommandID)) {
		t.Fatalf("restarted provider operations = %v", got)
	}
}

func TestPartialProtectedWriteStaysUnknownAcrossRestart(t *testing.T) {
	root := t.TempDir()
	barrier := &fakeBarrier{ttl: 1000}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	a := protectedClaim(t, "inbox-partial", 7)
	in := &loopInput{Args: a, Status: loopv1.StatusQueued, ThreadID: "previous-thread"}
	st := loopState{
		Key: a.SessionKey, ConversationID: a.ConversationID, AgentID: a.AgentID, Principal: "p",
		ThreadID: in.ThreadID, Executor: a.Manifest.Executor, Digest: a.Manifest.Digest, Inputs: map[string]*loopInput{a.Input.CommandID: in},
	}
	host := NewAssistantLoops(AssistantLoopsConfig{Root: root, Link: barrier})
	if err := os.MkdirAll(host.stateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	write := loopWriteContext{Context: t.Context(), loops: host, session: &loopSession{key: a.SessionKey, st: st}, input: in}
	err := write.LoopWrite(loopv1.WriteTurnStart, 2, func(time.Time) (int, error) { return 1, io.ErrUnexpectedEOF })
	if !errors.Is(err, io.ErrShortWrite) || !in.Given || len(in.Writes) != 1 || in.Writes[0].Request.Outcome != loopv1.WriteUnknown {
		t.Fatalf("partial write recorded as %+v, %v", in, err)
	}
	server := guardedServer{newFakeAgentServer()}
	_, _ = startProtectedLoops(t, root, barrier, server, reports)
	eventually(t, "partial input is unknown after restart", func() bool {
		return reports.last(a.HostCommandID).Status == loopv1.StatusOutcomeUnknown
	})
	if got := server.history(); len(got) != 0 {
		t.Fatalf("restart replayed the old input: %v", got)
	}
}

// TestProtectedClaimWithoutItsFrozenIdentityIsInvalidBeforeAnyCLIIO: each broken claim is refused as invalid arguments before any I/O.
func TestProtectedClaimWithoutItsFrozenIdentityIsInvalidBeforeAnyCLIIO(t *testing.T) {
	cases := map[string]func(a *loopv1.InputArgs){
		"host command ID differs from the claim": func(a *loopv1.InputArgs) { a.HostCommandID = "other" },
		"no fence":                               func(a *loopv1.InputArgs) { a.Fence = 0 },
		"no basis":                               func(a *loopv1.InputArgs) { a.Basis, a.Input.Basis = nil, nil },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLoopFixture(t, "", 0, nil)
			args := protectedClaim(t, "inbox-1", 7)
			edit(&args)
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			expectRefusal(t, f, ports.HostCommand{ID: "inbox-1", Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, "invalid_args")
		})
	}
	t.Run("tools kind without the frozen catalogue", func(t *testing.T) {
		f := newLoopFixture(t, "", 0, nil)
		args := protectedClaim(t, "inbox-1", 7)
		args.Manifest.Tools, args.Manifest.Catalog, args.Manifest.ToolProfile = nil, "", ""
		args.Manifest = freezeManifest(args.Manifest)
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		expectRefusal(t, f, ports.HostCommand{ID: "inbox-1", Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, "invalid_args")
	})
}

// TestClaimWithAnotherBasisOnEachCopyIsRefusedBeforeAnyCLIIO: the basis rides on the arguments and on the input, and a claim whose two
// copies are not the same basis is refused before any I/O and never joins the queue.
func TestClaimWithAnotherBasisOnEachCopyIsRefusedBeforeAnyCLIIO(t *testing.T) {
	cases := map[string]func(a *loopv1.InputArgs){
		"basis on the arguments only": func(a *loopv1.InputArgs) { a.Input.Basis = nil },
		"basis on the input only":     func(a *loopv1.InputArgs) { a.Basis = nil },
		"copies differ":               func(a *loopv1.InputArgs) { a.Basis = &loopv1.Basis{BindingGeneration: 1} },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			f := newLoopFixture(t, "", 0, nil)
			args := protectedClaim(t, "inbox-1", 7)
			edit(&args)
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			expectRefusal(t, f, ports.HostCommand{ID: "inbox-1", Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, "invalid_args")
		})
	}
}
