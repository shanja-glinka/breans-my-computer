package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type fakeAgentServer struct {
	// historyErr, when set, is what UserMessages answers (a thread whose process kept no history).
	historyErr error
	mu         sync.Mutex
	events     chan ports.AgentEvent
	done       chan struct{}
	threads    []string
	turns      int
	active     map[string]string
	calls      []string
	dropSteer  bool
	steerErr   error
	messages   map[string][]ports.ThreadUserMessage
	inputs     map[string]ports.TurnInput
	tools      func(context.Context, ports.ToolCall) ports.ToolResult
	closed     bool
	resumeErr  error
	// missing is a thread the server has no history of, so it cannot start a turn in it.
	missing string
	// missingAnswers makes the refusal of missing the answer to the written request, as the Codex server does.
	missingAnswers bool
	// endInSteer ends the running turn inside the steer call, before its answer (a race of review F02).
	endInSteer bool
	interrupts int
	// prefix starts the thread and turn ids of this server, so the servers of two logins never share them, as real ones do not.
	prefix string
}

func newFakeAgentServer() *fakeAgentServer {
	return &fakeAgentServer{events: make(chan ports.AgentEvent, 256), done: make(chan struct{}), active: map[string]string{}, messages: map[string][]ports.ThreadUserMessage{}, inputs: map[string]ports.TurnInput{}}
}

func (f *fakeAgentServer) log(s string) { f.calls = append(f.calls, s) }

func (f *fakeAgentServer) StartThread(_ context.Context, spec ports.ThreadSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := fmt.Sprintf("%sthread-%d", f.prefix, len(f.threads)+1)
	f.threads = append(f.threads, id)
	f.log("start_thread:" + spec.BaseInstructions)
	return id, nil
}

func (f *fakeAgentServer) ResumeThread(_ context.Context, thread string, _ ports.ThreadSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("resume:" + thread)
	if f.resumeErr != nil {
		return f.resumeErr
	}
	if !slices.Contains(f.threads, thread) {
		return ports.ErrThreadNotFound
	}
	return nil
}

func (f *fakeAgentServer) StartTurn(_ context.Context, thread string, in ports.TurnInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turns++
	turn := fmt.Sprintf("%sturn-%d", f.prefix, f.turns)
	f.active[thread] = turn
	f.log("start_turn:" + in.ClientMessageID + ":" + in.Text)
	f.inputs[in.ClientMessageID] = in
	f.messages[thread] = append(f.messages[thread], ports.ThreadUserMessage{ClientMessageID: in.ClientMessageID, TurnID: turn, TurnStatus: "inProgress"})
	f.events <- ports.AgentEvent{Kind: ports.AgentTurnStarted, ThreadID: thread, TurnID: turn}
	f.events <- ports.AgentEvent{Kind: ports.AgentUserMessageCompleted, ThreadID: thread, TurnID: turn, ClientMessageID: in.ClientMessageID}
	return turn, nil
}

func (f *fakeAgentServer) SteerTurn(_ context.Context, thread, expected string, in ports.TurnInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log("steer:" + in.ClientMessageID)
	if f.steerErr != nil {
		return "", f.steerErr
	}
	if f.active[thread] != expected {
		return "", ports.ErrNoActiveTurn
	}
	f.inputs[in.ClientMessageID] = in
	if !f.dropSteer {
		f.events <- ports.AgentEvent{Kind: ports.AgentUserMessageCompleted, ThreadID: thread, TurnID: expected, ClientMessageID: in.ClientMessageID}
		f.messages[thread] = append(f.messages[thread], ports.ThreadUserMessage{ClientMessageID: in.ClientMessageID, TurnID: expected, TurnStatus: "inProgress"})
	}
	if f.endInSteer {
		delete(f.active, thread)
		for i, m := range f.messages[thread] {
			if m.TurnID == expected {
				f.messages[thread][i].TurnStatus = "completed"
			}
		}
		f.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: expected, Status: "completed"}
	}
	return expected, nil
}

func (f *fakeAgentServer) InterruptTurn(_ context.Context, thread, turn string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupts++
	if f.active[thread] == turn {
		delete(f.active, thread)
		f.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: turn, Status: "interrupted"}
	}
	return nil
}

func (f *fakeAgentServer) UserMessages(_ context.Context, thread string) ([]ports.ThreadUserMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.historyErr != nil {
		return nil, f.historyErr
	}
	return slices.Clone(f.messages[thread]), nil
}

func (f *fakeAgentServer) Events() <-chan ports.AgentEvent { return f.events }
func (f *fakeAgentServer) Done() <-chan struct{}           { return f.done }

func (f *fakeAgentServer) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.events)
		close(f.done)
	}
	return nil
}

// finish ends the running turn of thread, after the agent wrote text outside tools.
func (f *fakeAgentServer) finish(thread, text string) {
	f.mu.Lock()
	turn := f.active[thread]
	delete(f.active, thread)
	for i, m := range f.messages[thread] {
		if m.TurnID == turn {
			f.messages[thread][i].TurnStatus = "completed"
		}
	}
	f.mu.Unlock()
	f.events <- ports.AgentEvent{Kind: ports.AgentTokenUsage, ThreadID: thread, Usage: &ports.AgentUsage{InputTokens: 100, OutputTokens: 10}}
	if text != "" {
		f.events <- ports.AgentEvent{Kind: ports.AgentMessageCompleted, ThreadID: thread, TurnID: turn, Text: text}
	}
	f.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: turn, Status: "completed"}
}

func (f *fakeAgentServer) turnCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.turns
}

func (f *fakeAgentServer) input(id string) ports.TurnInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inputs[id]
}

func (f *fakeAgentServer) history() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

type fakeServerLauncher struct {
	mu      sync.Mutex
	servers []*fakeAgentServer
	next    func() *fakeAgentServer
}

func (l *fakeServerLauncher) Launch(_ context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	srv := newFakeAgentServer()
	if l.next != nil {
		// The prepared server answers the first launch only; a later launch gets a new process, as a real one would.
		srv, l.next = l.next(), nil
	}
	srv.tools = spec.ToolCalls
	l.servers = append(l.servers, srv)
	return guardedServer{srv}, nil
}

func (l *fakeServerLauncher) last() *fakeAgentServer {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.servers) == 0 {
		return nil
	}
	return l.servers[len(l.servers)-1]
}

type fakeLoopLink struct {
	mu   sync.Mutex
	acts []loopv1.ActRequest
	lose bool
}

func (l *fakeLoopLink) Act(_ context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.acts = append(l.acts, in)
	if l.lose {
		return loopv1.ActReceipt{}, errors.New("answer lost")
	}
	return loopv1.ActReceipt{Status: loopv1.ActApplied, Text: "sent as [9]"}, nil
}

func (l *fakeLoopLink) all() []loopv1.ActRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.acts)
}

type loopReports struct {
	mu          sync.Mutex
	by          map[string][]loopv1.InputResult
	rejectFinal bool
}

func (r *loopReports) report(_ context.Context, id string, u ports.HostCommandUpdate) error {
	var res loopv1.InputResult
	_ = json.Unmarshal(u.Result, &res)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.by[id] = append(r.by[id], res)
	if r.rejectFinal && res.Status == loopv1.StatusDone {
		return errors.New("final report unavailable")
	}
	return nil
}

func (r *loopReports) last(id string) loopv1.InputResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.by[id]
	if len(list) == 0 {
		return loopv1.InputResult{}
	}
	return list[len(list)-1]
}

type loopFixture struct {
	loops    *AssistantLoops
	launcher *fakeServerLauncher
	link     *fakeBarrier
	reports  *loopReports
	root     string
	cancel   context.CancelFunc
}

func newLoopFixture(t *testing.T, root string, maxActive int, check func(string) []string, fetchers ...ports.AttachmentFetcher) *loopFixture {
	t.Helper()
	return newLoopFixtureWith(t, root, maxActive, check, nil, fetchers...)
}

// newLoopFixtureWith is newLoopFixture with the config changed by tune before the loops start.
func newLoopFixtureWith(t *testing.T, root string, maxActive int, check func(string) []string, tune func(*AssistantLoopsConfig), fetchers ...ports.AttachmentFetcher) *loopFixture {
	t.Helper()
	if root == "" {
		root = t.TempDir()
	}
	f := &loopFixture{launcher: &fakeServerLauncher{}, link: &fakeBarrier{ttl: 1000}, reports: &loopReports{by: map[string][]loopv1.InputResult{}}, root: root}
	cfg := AssistantLoopsConfig{
		Launcher: f.launcher, Link: f.link, Report: f.reports.report, Check: check, Root: root, MaxActive: maxActive,
		Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/codex"}, nil, nil
		},
		WriteFence: func(string) bool { return true }, Log: slog.New(slog.DiscardHandler),
	}
	if len(fetchers) != 0 {
		cfg.Fetcher = fetchers[0]
	}
	if tune != nil {
		tune(&cfg)
	}
	f.loops = NewAssistantLoops(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	if err := f.loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = f.loops.Close() })
	return f
}

// loopArgs builds the arguments Orchestrator's claim hands a Tools input: the complete frozen catalogue of the text profile with its
// digest (tag only tells one manifest from another), the basis on both copies, the host command ID equal to the input ID and a
// positive permit fence.
func loopArgs(session, id string, seq int64, tag string) loopv1.InputArgs {
	basis := &loopv1.Basis{}
	return loopv1.InputArgs{
		StrictOrder: true,
		SessionKey:  session, ConversationID: "conv-" + session, AgentID: "agent", AgentName: "Сорока",
		Manifest:  toolsManifest("prompt "+tag, "codex"),
		Input:     loopv1.Input{CommandID: id, Kind: loopv1.KindMessage, Seq: seq, Text: "text " + id, Bootstrap: "boot", Basis: basis},
		ExpiresAt: time.Now().Add(time.Minute), Trace: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		Basis: basis, HostCommandID: id, Fence: 1,
	}
}

// toolsManifest is a frozen Tools manifest: the complete catalogue of the text profile, signed with the digest over it.
func toolsManifest(systemPrompt, executor string) loopv1.Manifest {
	return profileManifest(systemPrompt, executor, loopv1.ToolProfileText)
}

// profileManifest is a frozen manifest with the complete catalogue of profile, signed with the digest over it.
func profileManifest(systemPrompt, executor, profile string) loopv1.Manifest {
	m := loopv1.Manifest{
		SystemPrompt: systemPrompt, Executor: executor, Model: "model", Effort: "medium", BehaviorVersion: 1, BehaviorDigest: "sha256:behavior",
		Catalog: "catalogue-v1", ToolProfile: profile,
	}
	if loopv1.ComputerToolProfile(profile) {
		m.HelperTextLimitRunes = 32
	}
	for _, name := range loopv1.RequiredTools(m.ToolProfile) {
		m.Tools = append(m.Tools, loopv1.ManifestTool{Name: name, Description: name, SchemaVersion: "1", InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	return freezeManifest(m)
}

// freezeManifest signs a manifest with the digest over its current content.
func freezeManifest(m loopv1.Manifest) loopv1.Manifest {
	digest, err := m.ComputeDigest()
	if err != nil {
		panic(err)
	}
	m.Digest = digest
	return m
}

func (f *loopFixture) send(t *testing.T, args loopv1.InputArgs) {
	t.Helper()
	raw, _ := json.Marshal(args)
	f.loops.Handle(context.Background(), ports.HostCommand{ID: args.Input.CommandID, Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, func(u ports.HostCommandUpdate) {
		t.Errorf("command %s refused: %+v", args.Input.CommandID, u)
	})
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *loopFixture) status(id string) string { return f.reports.last(id).Status }

// TestFirstInputStartsAThreadAndATurnAndIsDoneWithTheTurnsUsage: the first input opens the thread with the manifest, starts a turn
// with its command id as the client id and the bootstrap before its text, and is done with the turn's usage when the turn ends.
func TestFirstInputStartsAThreadAndATurnAndIsDoneWithTheTurnsUsage(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	h := srv.history()
	if len(h) < 2 || h[0] != "start_thread:prompt d1" || h[1] != "start_turn:c1:boot\n\ntext c1" {
		t.Fatalf("calls %q", h)
	}
	srv.finish("thread-1", "")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	res := f.reports.last("c1")
	if res.Usage == nil || res.Usage.InputTokens != 100 || res.FirstOfTurn != "c1" || res.ThreadID != "thread-1" || res.Stages.DeliveredMS == 0 {
		t.Fatalf("result %+v", res)
	}
}

// TestFinalReportRetriesUnderInboxID: the input is reported under the inbox command ID of its claim while the provider turn keeps the
// ID of the input, and a final report the link did not acknowledge is attempted again under the inbox ID.
func TestFinalReportRetriesUnderInboxID(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.reports.mu.Lock()
	f.reports.rejectFinal = true
	f.reports.mu.Unlock()
	const inputID, hostCommandID = "messenger-input", "inbox-command"
	args := loopArgs("s1", inputID, 1, "d1")
	args.HostCommandID, args.Fence = hostCommandID, 7
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	f.loops.Handle(t.Context(), ports.HostCommand{ID: hostCommandID, Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, func(update ports.HostCommandUpdate) {
		t.Errorf("command refused: %+v", update)
	})
	eventually(t, "delivered under inbox ID", func() bool { return f.status(hostCommandID) == loopv1.StatusDelivered })
	srv := f.launcher.last()
	if h := srv.history(); len(h) < 2 || h[1] != "start_turn:"+inputID+":boot\n\ntext "+inputID {
		t.Fatalf("provider recovery ID is not the input ID: %q", h)
	}
	srv.finish("thread-1", "")
	eventually(t, "final report attempted but not acknowledged", func() bool { return f.status(hostCommandID) == loopv1.StatusDone })
	f.cancel()
	if err := f.loops.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := newLoopFixtureWithState(t, f.root, newFakeAgentServer(), func(*loopState) {})
	eventually(t, "pending report replayed under the inbox ID", func() bool {
		return restarted.status(hostCommandID) == loopv1.StatusDone
	})
	if result := restarted.reports.last(hostCommandID); result.FirstOfTurn != inputID || restarted.status(inputID) != "" {
		t.Fatalf("replayed report used a different identity: %+v", result)
	}
}

func TestLoopToolRequestUsesTheClaimedChatLimitInRunes(t *testing.T) {
	call := ports.ToolCall{Tool: loopv1.ToolComputerTask, ThreadID: "thread", TurnID: "turn", CallID: "call"}
	receipt := loopv1.ActReceipt{Status: loopv1.ActRefused, Text: "ёжx"}
	for _, limit := range []int{2, 3} {
		args := loopv1.InputArgs{
			StrictOrder: true,
			Manifest:    loopv1.Manifest{ToolProfile: loopv1.ToolProfileComputer, HelperTextLimitRunes: limit},
		}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		var claimed loopv1.InputArgs
		if err := json.Unmarshal(raw, &claimed); err != nil {
			t.Fatal(err)
		}
		s := loopSession{st: loopState{Inputs: map[string]*loopInput{"origin": {Args: claimed}}}}
		req, err := s.toolRequest(call, []string{"origin"})
		if err != nil || req.HelperTextLimitRunes != limit || req.HelperTextLimitBytes != 4*limit {
			t.Fatalf("Chat limit %d at the host: %+v, %v", limit, req, err)
		}
		if err := receipt.ValidateFor(req); (err == nil) != (limit == 3) {
			t.Fatalf("same multi-byte text at Chat limit %d: %v", limit, err)
		}
	}
}

// TestInputDuringATurnJoinsItBySteer: a second input of the session while a turn runs is steered into that turn and is done with
// it, without usage of its own (F6).
func TestInputDuringATurnJoinsItBySteer(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	srv := f.launcher.last()
	srv.finish("thread-1", "")
	eventually(t, "both done", func() bool { return f.status("c1") == loopv1.StatusDone && f.status("c2") == loopv1.StatusDone })
	if r := f.reports.last("c2"); r.Usage != nil || r.FirstOfTurn != "c1" {
		t.Fatalf("steered result %+v", r)
	}
	if srv.turnCount() != 1 {
		t.Fatalf("turns = %d, want 1", srv.turnCount())
	}
}

// TestSteerRefusedStartsANewTurn: a steer the server refuses because the turn ended waits for that turn's end, then the input
// starts a turn of its own.
func TestSteerRefusedStartsANewTurn(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.mu.Lock()
	srv.steerErr = ports.ErrNoActiveTurn
	srv.mu.Unlock()
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "steer tried", func() bool { return slices.Contains(srv.history(), "steer:c2") })
	srv.finish("thread-1", "")
	eventually(t, "second turn", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if f.status("c1") != loopv1.StatusDone || srv.turnCount() != 2 {
		t.Fatalf("c1 %s turns %d", f.status("c1"), srv.turnCount())
	}
}

// TestSteeredInputTheTurnNeverTookIsUnknownAndNeverGivenAgain: an accepted steer whose input the ended turn never showed is not called
// done and is not given again as a new turn: the host cannot tell whether the model saw it, so it ends unknown (review F15).
func TestSteeredInputTheTurnNeverTookIsUnknownAndNeverGivenAgain(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.mu.Lock()
	srv.dropSteer = true
	srv.mu.Unlock()
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "steered", func() bool { return f.status("c2") == loopv1.StatusSteered })
	srv.finish("thread-1", "")
	eventually(t, "unknown", func() bool { return f.status("c2") == loopv1.StatusOutcomeUnknown })
	if srv.turnCount() != 1 {
		t.Fatalf("turns = %d, want 1", srv.turnCount())
	}
}

// TestSayCallGoesToMessengerUnderTheActionKey: a say of the model goes to Messenger keyed by thread, turn and call ids, with the
// turn's inputs and the input's trace; a say the check refuses never leaves the host.
func TestSayCallGoesToMessengerUnderTheActionKey(t *testing.T) {
	f := newLoopFixture(t, "", 0, func(md string) []string {
		if md == "bad" {
			return []string{"close the code block"}
		}
		return nil
	})
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	bad := srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-0", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"bad"}`)})
	if bad.Success || len(f.link.all()) != 0 {
		t.Fatalf("refused say reached Messenger: %+v", bad)
	}
	res := srv.tools(context.Background(), ports.ToolCall{ThreadID: "thread-1", TurnID: "turn-1", CallID: "call-1", Tool: loopv1.ToolSay, Arguments: json.RawMessage(`{"text":"привет"}`)})
	acts := f.link.all()
	if !res.Success || len(acts) != 1 || acts[0].ActionKey != "thread-1:turn-1:call-1" || !slices.Equal(acts[0].CommandIDs, []string{"c1"}) || acts[0].Trace == "" || acts[0].SessionID != "s1" {
		t.Fatalf("result %+v acts %+v", res, acts)
	}
	srv.finish("thread-1", "итоговый текст")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	if n := len(f.link.all()); n != 1 {
		t.Fatalf("a turn with a say published its final text too: %d acts", n)
	}
}

// TestTurnWithoutVisibleActionPublishesItsFinalText: the final text of a turn that said nothing is published once, marked as the
// host's (F16).
func TestTurnWithoutVisibleActionPublishesItsFinalText(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "ответ без say")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	acts := f.link.all()
	if len(acts) != 1 || !acts[0].HostFinal || acts[0].ActionKey != "thread-1:turn-1:final" || acts[0].Tool != loopv1.ToolSay {
		t.Fatalf("acts %+v", acts)
	}
}

// TestInputPastItsTimeIsNotGiven: an input whose time ended before it was given is undelivered and never reaches the thread (F5).
func TestInputPastItsTimeIsNotGiven(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	args := loopArgs("s1", "c1", 1, "d1")
	args.ExpiresAt = time.Now().Add(-time.Second)
	f.send(t, args)
	eventually(t, "undelivered", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
	if r := f.reports.last("c1"); r.Reason != "expired" {
		t.Fatalf("result %+v", r)
	}
	if srv := f.launcher.last(); srv != nil && srv.turnCount() != 0 {
		t.Fatalf("expired input started a turn")
	}
}

// TestAGapOfSeqGoesOnAtOnce: a later input after a gap of seq is given without waiting for the missing one: the Orchestrator closes the
// gap by the strict order of the session (IMPL-084 phase 4-ORD), so the host keeps no gap timer.
func TestAGapOfSeqGoesOnAtOnce(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1 delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.launcher.last().finish("thread-1", "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
	f.send(t, loopArgs("s1", "c3", 3, "d1"))
	eventually(t, "c3 delivered", func() bool { return f.status("c3") == loopv1.StatusDelivered })
}

// TestRestartChecksGivenInputs: after a restart an input given before the stop is done when its turn completed in the thread and unknown
// when the thread does not show it; it is never given again, since the host cannot tell whether the model saw it.
func TestRestartChecksGivenInputs(t *testing.T) {
	root := t.TempDir()
	srv := newFakeAgentServer()
	f := newLoopFixture(t, root, 0, nil)
	f.launcher.next = func() *fakeAgentServer { return srv }
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.cancel()
	_ = f.loops.Close()
	time.Sleep(50 * time.Millisecond)
	// The thread kept c1 with a completed turn; c2 and c3 were marked given but never reached it.
	srv2 := newFakeAgentServer()
	srv2.threads = []string{"thread-1"}
	srv2.messages["thread-1"] = []ports.ThreadUserMessage{{ClientMessageID: "c1", TurnID: "turn-1", TurnStatus: "completed"}}
	g := newLoopFixtureWithState(t, root, srv2, func(st *loopState) {
		for _, id := range []string{"c2", "c3"} {
			a := loopArgs("s1", id, 2, "d1")
			if id == "c3" {
				a.Input.Seq = 3
			}
			st.Inputs[id] = &loopInput{Args: a, Given: true, Status: loopv1.StatusDelivered, Taken: time.Now()}
		}
	})
	eventually(t, "c1 done", func() bool { return g.status("c1") == loopv1.StatusDone })
	eventually(t, "c2 unknown", func() bool { return g.status("c2") == loopv1.StatusOutcomeUnknown })
	eventually(t, "c3 unknown", func() bool { return g.status("c3") == loopv1.StatusOutcomeUnknown })
	if srv2.turnCount() != 0 {
		t.Fatalf("a restart gave an input again: %d turns", srv2.turnCount())
	}
}

// newLoopFixtureWithState edits the kept state of session s1 under root, then starts a runtime whose server is srv.
func newLoopFixtureWithState(t *testing.T, root string, srv *fakeAgentServer, edit func(*loopState)) *loopFixture {
	t.Helper()
	path := root + "/loop-state/s1.json"
	raw, err := readFileForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	var st loopState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	edit(&st)
	raw, _ = json.Marshal(st)
	if err := writeFileForTest(path, raw); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{launcher: &fakeServerLauncher{next: func() *fakeAgentServer { return srv }}, link: &fakeBarrier{ttl: 1000}, reports: &loopReports{by: map[string][]loopv1.InputResult{}}, root: root}
	f.loops = NewAssistantLoops(AssistantLoopsConfig{
		Launcher: f.launcher, Link: f.link, Report: f.reports.report, Root: root,
		Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/codex"}, nil, nil
		},
		WriteFence: func(string) bool { return true }, Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	if err := f.loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = f.loops.Close() })
	return f
}

// TestMaxActiveBoundsTurnsAcrossSessions: with one slot a second session waits until the first turn ends.
func TestMaxActiveBoundsTurnsAcrossSessions(t *testing.T) {
	f := newLoopFixture(t, "", 1, nil)
	f.send(t, loopArgs("s1", "a1", 1, "d1"))
	eventually(t, "a1 delivered", func() bool { return f.status("a1") == loopv1.StatusDelivered })
	f.send(t, loopArgs("s2", "b1", 1, "d1"))
	time.Sleep(200 * time.Millisecond)
	if st := f.status("b1"); st != loopv1.StatusQueued {
		t.Fatalf("b1 = %q while the only slot is taken", st)
	}
	f.launcher.last().finish("thread-1", "")
	eventually(t, "b1 delivered", func() bool { return f.status("b1") == loopv1.StatusDelivered })
}

// TestNewManifestStartsANewThread: an input with another manifest digest starts a new thread with its bootstrap.
func TestNewManifestStartsANewThread(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "c1", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.finish("thread-1", "")
	eventually(t, "c1 done", func() bool { return f.status("c1") == loopv1.StatusDone })
	f.send(t, loopArgs("s1", "c2", 2, "d2"))
	eventually(t, "c2", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if r := f.reports.last("c2"); r.ThreadID != "thread-2" {
		t.Fatalf("c2 went to %s", r.ThreadID)
	}
}

// TestRepeatedCommandStartsNothing: a second delivery of the same command neither queues nor starts anything.
func TestRepeatedCommandStartsNothing(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	f.launcher.last().finish("thread-1", "")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	time.Sleep(100 * time.Millisecond)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	time.Sleep(100 * time.Millisecond)
	if srv := f.launcher.last(); srv.turnCount() != 1 {
		t.Fatalf("turns = %d, want 1", srv.turnCount())
	}
}

func TestRestartWaitsForAssistantAfterCommandReturns(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	gate := NewGate()
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	if gate.drainForRestart(t.Context(), time.Second, f.loops) || gate.Closed() {
		t.Fatal("restart interrupted the assistant or blocked follow-ups")
	}
	f.launcher.last().finish("thread-1", "")
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	if !gate.drainForRestart(t.Context(), time.Second, f.loops) || !gate.Closed() {
		t.Fatal("idle assistant held the restart")
	}
}
