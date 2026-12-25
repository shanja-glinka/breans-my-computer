package fakecli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// The live conversation of the fake (IMPL-120): the model of an assistant session is replaced and nothing else. The host's loop, its
// protected writes, the tools, their receipts and the delivery are the ones of a real host, so a stand answers in a personal chat and a
// rehearsal proves the whole way of a reply, a reminder and a file.
//
// The fake answers the newest message of a person, read from the row Messenger writes ("[12] Name: text"). Marks in that message choose the
// tools: [fake:remind=<minutes>] sets a reminder first, [fake:file=<name>] sends a text longer than one message, which the product
// delivers as a file. A document the host put into the input is quoted back, as a model that read it would, so a word that is only inside an
// attached file is said only when the file reached the model. An input no person wrote (a plan, a reaction, an initiative) ends in silence, as a real agent may choose.

// ackTimeout bounds the wait for the host to record the turn before the model may act.
const ackTimeout = 30 * time.Second

var (
	assistantRowRe = regexp.MustCompile(`(?m)^\[\d+\] [^\n:]*: (.*)$`)
	// assistantDocumentRe is how the host hands the text of an attached document: the line about the file, its name and the content.
	assistantDocumentRe = regexp.MustCompile(`(?m)^Файл «[^\n]*» \(сообщение [^\n)]*\): [^\n]*\n\n### [^\n]*\n((?s:.*))`)
	// assistantWakes are the words of Messenger in an input that a person did not send.
	assistantWakes = []string{ //nolint:gochecknoglobals // a read-only list
		"\nYour own plan woke this assignment: ", "\nInitiative context v1\n", "\nA reaction interrupts nothing: ", "\nScheduled watch. ",
	}
)

// WithAssistant returns a copy that also serves live conversations and reports version as the version of its CLI: a host announces the
// live conversation only for a version that is known to serve it.
func (e *Executor) WithAssistant(version string) *Executor {
	c := *e
	c.version = version
	return &c
}

var _ ports.AgentServerLauncher = (*Executor)(nil)

// Launch implements [ports.AgentServerLauncher]: the server lives in the process of the host and starts nothing.
func (e *Executor) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec.ToolCalls == nil {
		return nil, errors.New("fake: a live conversation needs its tools")
	}
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &assistantServer{
		executor: e, call: spec.ToolCalls, life: life, stop: stop,
		events: make(chan ports.AgentEvent, 16), done: make(chan struct{}), threads: map[string]*assistantThread{},
	}
	go func() {
		// The events end only after the last turn wrote its own.
		<-life.Done()
		s.turns.Wait()
		close(s.events)
		close(s.done)
	}()
	return s, nil
}

type assistantThread struct {
	cwd      string
	tools    []string
	messages []ports.ThreadUserMessage
	usage    ports.AgentUsage
	turn     *assistantTurn
}

type assistantTurn struct {
	id, thread string
	in         ports.TurnInput
	tools      []string
	ready      chan struct{}
	acked      bool
	cancel     context.CancelFunc
}

type assistantServer struct {
	executor *Executor
	call     func(context.Context, ports.ToolCall) ports.ToolResult
	life     context.Context //nolint:containedctx // the life of the server, as a process has
	stop     context.CancelFunc
	turns    sync.WaitGroup
	events   chan ports.AgentEvent
	done     chan struct{}

	mu      sync.Mutex
	threads map[string]*assistantThread
}

// loopWriter is the write gate the host puts into the context of a protected conversation.
type loopWriter interface {
	LoopWrite(operation string, size int, write func(time.Time) (int, error)) error
}

// write passes an effect through the host's gate; without one nothing is accepted.
func (s *assistantServer) write(ctx context.Context, operation string, size int, effect func() error) error {
	gate, ok := ctx.(loopWriter)
	if !ok {
		return fmt.Errorf("%w: fake: no write gate", ports.ErrNotStarted)
	}
	return gate.LoopWrite(operation, max(1, size), func(deadline time.Time) (int, error) {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return 0, context.DeadlineExceeded
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.life.Err() != nil {
			return 0, ports.ErrServerExited
		}
		if err := effect(); err != nil {
			return 0, err
		}
		return max(1, size), nil
	})
}

// SupportsProtectedWrites reports that every input passes the host's gate and waits until the host recorded the turn.
func (s *assistantServer) SupportsProtectedWrites() bool { return true }

// StartThread implements [ports.AgentServer].
func (s *assistantServer) StartThread(ctx context.Context, spec ports.ThreadSpec) (string, error) {
	id := rand.Text()
	tools := make([]string, 0, len(spec.DynamicTools))
	for _, t := range spec.DynamicTools {
		tools = append(tools, t.Name)
	}
	err := s.write(ctx, loopv1.WriteThreadStart, len(spec.BaseInstructions), func() error {
		s.threads[id] = &assistantThread{cwd: spec.Cwd, tools: tools}
		return nil
	})
	return id, err
}

// ResumeThread implements [ports.AgentServer].
func (s *assistantServer) ResumeThread(ctx context.Context, threadID string, _ ports.ThreadSpec) error {
	return s.write(ctx, loopv1.WriteThreadResume, len(threadID), func() error {
		if s.threads[threadID] == nil {
			return ports.ErrThreadNotFound
		}
		return nil
	})
}

// StartTurn implements [ports.AgentServer].
func (s *assistantServer) StartTurn(ctx context.Context, threadID string, in ports.TurnInput) (string, error) {
	turn := &assistantTurn{id: rand.Text(), thread: threadID, in: in, ready: make(chan struct{})}
	err := s.write(ctx, loopv1.WriteTurnStart, len(in.Text), func() error {
		t := s.threads[threadID]
		if t == nil {
			return ports.ErrThreadNotFound
		}
		if t.turn != nil {
			return errors.New("fake: a turn is running")
		}
		life, cancel := context.WithCancel(s.life)
		turn.tools, turn.cancel, t.turn = t.tools, cancel, turn
		t.messages = append(t.messages, ports.ThreadUserMessage{ClientMessageID: in.ClientMessageID, TurnID: turn.id, TurnStatus: "inProgress"})
		s.turns.Go(func() { s.run(life, turn) })
		return nil
	})
	if err != nil && turn.cancel != nil {
		// The host refused the input after it was taken: the turn must not act.
		turn.cancel()
	}
	return turn.id, err
}

// AcknowledgeTurn releases a turn after the host recorded its id.
func (s *assistantServer) AcknowledgeTurn(threadID, turnID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.threads[threadID]
	if t == nil || t.turn == nil || t.turn.id != turnID {
		return ports.ErrNoActiveTurn
	}
	if !t.turn.acked {
		t.turn.acked = true
		close(t.turn.ready)
	}
	return nil
}

// SteerTurn implements [ports.AgentServer]: a later input waits its turn.
func (s *assistantServer) SteerTurn(_ context.Context, threadID, turnID string, _ ports.TurnInput) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.threads[threadID]; t != nil && t.turn != nil && t.turn.id == turnID {
		return "", ports.ErrSteerUnsupported
	}
	return "", ports.ErrNoActiveTurn
}

// InterruptTurn implements [ports.AgentServer].
func (s *assistantServer) InterruptTurn(_ context.Context, threadID, turnID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.threads[threadID]; t != nil && t.turn != nil && t.turn.id == turnID {
		t.turn.cancel()
	}
	return nil
}

// UserMessages implements [ports.AgentServer].
func (s *assistantServer) UserMessages(_ context.Context, threadID string) ([]ports.ThreadUserMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.threads[threadID]
	if t == nil {
		return nil, ports.ErrThreadNotFound
	}
	return slices.Clone(t.messages), nil
}

// ReadInputHistory returns the inputs of a thread without opening it.
func (s *assistantServer) ReadInputHistory(ctx context.Context, threadID, cwd string) ([]ports.ThreadUserMessage, error) {
	s.mu.Lock()
	t := s.threads[threadID]
	s.mu.Unlock()
	if t == nil || t.cwd != cwd {
		return nil, ports.ErrThreadNotFound
	}
	return s.UserMessages(ctx, threadID)
}

// Events implements [ports.AgentServer].
func (s *assistantServer) Events() <-chan ports.AgentEvent { return s.events }

// Done implements [ports.AgentServer].
func (s *assistantServer) Done() <-chan struct{} { return s.done }

// Close implements [ports.AgentServer].
func (s *assistantServer) Close() error {
	// Under the lock no turn starts between the check of the life and its end.
	s.mu.Lock()
	s.stop()
	s.mu.Unlock()
	<-s.done
	return nil
}

func (s *assistantServer) emit(turn *assistantTurn, ev ports.AgentEvent) {
	ev.ThreadID, ev.TurnID, ev.At = turn.thread, turn.id, time.Now()
	select {
	case s.events <- ev:
	case <-s.life.Done():
	}
}

func (s *assistantServer) run(ctx context.Context, turn *assistantTurn) {
	defer turn.cancel()
	status, reason := "completed", ""
	switch err := s.think(ctx, turn); {
	case err == nil:
	case errors.Is(err, context.Canceled):
		status = "interrupted"
	default:
		status, reason = "failed", err.Error()
	}
	s.mu.Lock()
	t := s.threads[turn.thread]
	t.turn = nil
	t.messages[len(t.messages)-1].TurnStatus = status
	t.usage.InputTokens += int64(len(turn.in.Text))
	t.usage.OutputTokens += 100
	usage := t.usage
	s.mu.Unlock()
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentTokenUsage, Usage: &usage})
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentTurnCompleted, Status: status, Error: reason})
}

// think is the turn of the model: the delay of the fake, then the tools the marks ask for and one say.
func (s *assistantServer) think(ctx context.Context, turn *assistantTurn) error {
	wait := time.NewTimer(ackTimeout)
	defer wait.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-wait.C:
		return failure("not_acknowledged")
	case <-turn.ready:
	}
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentTurnStarted})
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentUserMessageCompleted, ClientMessageID: turn.in.ClientMessageID})
	message, asked := personMessage(turn.in.Text)
	marks := ParseMarkers(message)
	delay := s.executor.delay
	if marks.Delay != nil {
		delay = *marks.Delay
	}
	if marks.Timeout {
		delay = 24 * time.Hour
	}
	pause := time.NewTimer(delay)
	defer pause.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-pause.C:
	}
	if marks.Fail {
		return failure("requested")
	}
	if !asked || marks.Abstain || !slices.Contains(turn.tools, loopv1.ToolSay) {
		return nil
	}
	text := fmt.Sprintf("Ответ fake %s: %s", s.executor.name, clip(withoutMarkers(message), 200))
	if document := assistantDocumentRe.FindStringSubmatch(turn.in.Text); document != nil {
		text += "\nВ приложенном файле: " + clip(document[1], 200)
	}
	if marks.Remind > 0 {
		if err := s.use(ctx, turn, "remind", loopv1.ToolAssignments, map[string]any{"ops": []map[string]any{
			{"op": "remind", "text": "Напоминание fake: " + clip(withoutMarkers(message), 200), "afterMinutes": marks.Remind},
		}}); err != nil {
			return err
		}
	}
	if marks.File != "" {
		text = longText()
	}
	return s.use(ctx, turn, "say", loopv1.ToolSay, map[string]any{"text": text})
}

// use calls a tool of the host. A refused tool ends the turn as a failure: the fake does not pretend that something was done.
func (s *assistantServer) use(ctx context.Context, turn *assistantTurn, id, tool string, args map[string]any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentToolCallStarted, Tool: tool})
	result := s.call(ctx, ports.ToolCall{ThreadID: turn.thread, TurnID: turn.id, CallID: turn.id + "-" + id, Tool: tool, Arguments: raw})
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentToolCallCompleted, Tool: tool})
	if err := ctx.Err(); err != nil {
		return err
	}
	if !result.Success {
		return failure(tool + "_refused")
	}
	return nil
}

// personMessage returns the newest message of a person in the input, and false for an input nobody wrote.
func personMessage(input string) (string, bool) {
	for _, wake := range assistantWakes {
		if strings.Contains(input, wake) {
			return "", false
		}
	}
	rows := assistantRowRe.FindAllStringSubmatch(input, -1)
	if len(rows) == 0 {
		return "", false
	}
	return rows[len(rows)-1][1], true
}

// longText is longer than any message of an agent may be, so the product moves it into a file (D-169).
func longText() string {
	var out strings.Builder
	for i := 1; i <= 800; i++ {
		out.WriteString(strconv.Itoa(10000 + i)[1:])
		out.WriteString(" abcdefghijklmnopqrstuvwxyz\n")
	}
	return out.String()
}
