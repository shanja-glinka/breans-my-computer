package modelapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"
)

const (
	agentThreads      = 8
	agentMessages     = 256
	agentHistoryBytes = 512 << 10
	agentAckTimeout   = 30 * time.Second
)

var _ ports.AgentServerLauncher = (*Executor)(nil)

// Launch creates a memory-only agent server bound to the host-checked principal.
func (e *Executor) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if spec.Principal == "" || (e.cfg.Provider != "gemini" && e.cfg.Provider != "deepseek") {
		return nil, errCredentials
	}
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &agentServer{
		executor: e, principal: spec.Principal, toolCalls: spec.ToolCalls, acknowledgment: spec.RequireTurnAcknowledgment,
		ctx: life, stop: stop, queue: make(chan *agentTurn, 1),
		events: make(chan ports.AgentEvent, 2*maxToolCalls+8), done: make(chan struct{}),
		threads: make(map[string]*agentThread),
	}
	go s.run()
	return s, nil
}

type agentServer struct {
	executor       *Executor
	principal      string
	toolCalls      func(context.Context, ports.ToolCall) ports.ToolResult
	acknowledgment bool
	ctx            context.Context
	stop           context.CancelFunc
	queue          chan *agentTurn
	events         chan ports.AgentEvent
	done           chan struct{}

	mu      sync.Mutex
	threads map[string]*agentThread
	order   []string
	active  *agentTurn
}

type agentThread struct {
	id, cwd, model, effort, system string
	ephemeral, image, search       bool
	tools                          []agentTool
	usage                          ports.AgentUsage
	messages                       []ports.ThreadUserMessage
	credential                     [sha256.Size]byte
	specDigest                     [sha256.Size]byte
	history                        []agentExchange
	historyBytes                   int
}

type agentExchange struct {
	User   string `json:"user"`
	Answer string `json:"assistant"`
}

type agentTool struct {
	definition toolDefinition
	schema     *jsonschema.Resolved
}

type agentTurn struct {
	id, clientID                          string
	key, model, effort, user, imagePrompt string
	input                                 []content
	published                             []string
	thread                                *agentThread
	ctx                                   context.Context
	cancel                                context.CancelFunc
	ready                                 chan struct{}
	acked                                 bool
}

type writeGate interface {
	LoopWrite(string, int, func(time.Time) (int, error)) error
}

func (s *agentServer) write(ctx context.Context, operation string, size int, queue func() error) error {
	if err := s.check(ctx); err != nil {
		return notStarted(err)
	}
	size = max(1, size)
	write := func(deadline time.Time) (int, error) {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return 0, context.DeadlineExceeded
		}
		if err := s.check(ctx); err != nil {
			return 0, err
		}
		if err := queue(); err != nil {
			return 0, err
		}
		return size, nil
	}
	if guard, ok := ctx.(writeGate); ok {
		return guard.LoopWrite(operation, size, write)
	}
	if s.acknowledgment {
		return notStarted(errors.New("model API loop write gate is unavailable"))
	}
	_, err := write(time.Time{})
	return err
}

func (s *agentServer) check(ctx context.Context) error {
	if s.ctx.Err() != nil {
		return ports.ErrServerExited
	}
	return ctx.Err()
}

func (s *agentServer) StartThread(ctx context.Context, spec ports.ThreadSpec) (string, error) {
	thread, err := s.prepareThread(spec)
	if err != nil {
		return "", notStarted(err)
	}
	err = s.write(ctx, loopv1.WriteThreadStart, len(spec.BaseInstructions), func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.check(ctx); err != nil {
			return err
		}
		if s.active != nil {
			return notStarted(errors.New("model API session is running a turn"))
		}
		thread.id = rand.Text()
		if len(s.order) == agentThreads {
			delete(s.threads, s.order[0])
			s.order = s.order[1:]
		}
		s.threads[thread.id] = thread
		s.order = append(s.order, thread.id)
		return nil
	})
	if err != nil {
		return "", err
	}
	return thread.id, nil
}

func (s *agentServer) prepareThread(spec ports.ThreadSpec) (*agentThread, error) {
	model, ok := s.executor.model(spec.Model)
	if !ok || len(spec.BaseInstructions) > loopv1.MaxSystemPromptBytes || len(spec.DynamicTools) > maxToolCalls ||
		spec.ApprovalPolicy != "" && spec.ApprovalPolicy != "never" {
		return nil, errBounds
	}
	if spec.GenerateImages && (s.executor.cfg.Provider != "gemini" || len(spec.DynamicTools) != 0) {
		return nil, errTools
	}
	if len(spec.DynamicTools) != 0 && s.toolCalls == nil {
		return nil, errTools
	}
	search, _ := spec.Config["web_search"].(string)
	signature, err := agentSpecDigest(spec)
	if err != nil {
		return nil, err
	}
	thread := &agentThread{
		specDigest: signature,
		model:      model, effort: spec.Effort, system: spec.BaseInstructions, cwd: spec.Cwd,
		ephemeral: spec.Ephemeral, image: spec.GenerateImages, search: search == "live",
	}
	names := make(map[string]bool, len(spec.DynamicTools))
	for _, tool := range spec.DynamicTools {
		if names[tool.Name] || !validToolName(tool.Name) || len(tool.Description) > 16<<10 {
			return nil, errTools
		}
		schema, validator, err := outputSchema(tool.InputSchema)
		if err != nil || validator == nil || schema["type"] != "object" {
			return nil, errTools
		}
		names[tool.Name] = true
		thread.tools = append(thread.tools, agentTool{
			definition: toolDefinition{name: tool.Name, description: tool.Description, schema: schema},
			schema:     validator,
		})
	}
	return thread, nil
}

func agentSpecDigest(spec ports.ThreadSpec) ([sha256.Size]byte, error) {
	data, err := json.Marshal(spec)
	if err != nil || len(data) > 4<<20 {
		return [sha256.Size]byte{}, errBounds
	}
	return sha256.Sum256(data), nil
}

func validToolName(name string) bool {
	return name != "" && len(name) <= 64 && strings.IndexFunc(name, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-", r)
	}) < 0
}

func (s *agentServer) ResumeThread(ctx context.Context, threadID string, spec ports.ThreadSpec) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	thread := s.threads[threadID]
	s.mu.Unlock()
	if thread == nil || thread.ephemeral || thread.image {
		return ports.ErrThreadNotFound
	}
	signature, err := agentSpecDigest(spec)
	if err != nil || signature != thread.specDigest {
		return ports.ErrThreadNotFound
	}
	return s.write(ctx, loopv1.WriteThreadResume, len(threadID), func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.threads[threadID] != thread {
			return ports.ErrThreadNotFound
		}
		return nil
	})
}

func (s *agentServer) StartTurn(ctx context.Context, threadID string, in ports.TurnInput) (string, error) {
	if err := s.check(ctx); err != nil {
		return "", notStarted(err)
	}
	s.mu.Lock()
	thread := s.threads[threadID]
	s.mu.Unlock()
	if thread == nil {
		return "", notStarted(ports.ErrThreadNotFound)
	}
	turn, err := s.prepareTurn(thread, in)
	if err != nil {
		return "", notStarted(err)
	}
	var queued bool
	size := len(in.ClientMessageID) + len(in.Text) + len(in.ImagePrompt)
	for _, p := range in.Images {
		size += len(p)
	}
	err = s.write(ctx, loopv1.WriteTurnStart, size, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.threads[threadID] != thread {
			return notStarted(ports.ErrThreadNotFound)
		}
		if s.active != nil {
			return notStarted(errors.New("model API session is running a turn"))
		}
		if slices.ContainsFunc(thread.messages, func(m ports.ThreadUserMessage) bool { return m.ClientMessageID == turn.clientID }) {
			return notStarted(errors.New("model API turn input was already queued"))
		}
		turn.id = rand.Text()
		// The lifetime of the queued turn is tied to the server and InterruptTurn,
		// after the host's deadline-limited write gate has admitted the input.
		turn.ctx, turn.cancel = context.WithTimeout(s.ctx, turnTimeout(ports.Turn{}))
		turn.ready = make(chan struct{})
		select {
		case s.queue <- turn:
		default:
			turn.cancel()
			return notStarted(errBounds)
		}
		s.active, queued = turn, true
		thread.messages = append(thread.messages, ports.ThreadUserMessage{
			ClientMessageID: turn.clientID, TurnID: turn.id, TurnStatus: "inProgress",
		})
		if len(thread.messages) > agentMessages {
			thread.messages = thread.messages[1:]
		}
		return nil
	})
	if err != nil {
		if queued {
			turn.cancel()
		}
		return "", err
	}
	if !s.acknowledgment {
		if err := s.AcknowledgeTurn(threadID, turn.id); err != nil {
			return "", err
		}
	}
	return turn.id, nil
}

func (s *agentServer) prepareTurn(thread *agentThread, in ports.TurnInput) (*agentTurn, error) {
	if in.ClientMessageID == "" || len(in.ClientMessageID) > 256 || len(in.Images) > loopv1.MaxInputAttachments {
		return nil, errBounds
	}
	model, effort := in.Model, in.Effort
	if model == "" {
		model = thread.model
	}
	if effort == "" {
		effort = thread.effort
	}
	model, ok := s.executor.model(model)
	if !ok {
		return nil, errBounds
	}
	key := s.executor.key(ports.Turn{Principal: s.principal, ProviderAPIKey: in.ProviderAPIKey})
	if key == "" {
		return nil, errCredentials
	}
	turn := &agentTurn{
		thread: thread, key: key, model: model, effort: effort, clientID: in.ClientMessageID, user: in.Text,
	}
	if thread.image {
		if strings.TrimSpace(in.ImagePrompt) == "" || len(in.ImagePrompt) > 16<<10 || len(in.Images) != 0 {
			return nil, errBounds
		}
		turn.imagePrompt = in.ImagePrompt
		return turn, nil
	}
	if in.ImagePrompt != "" {
		return nil, errBounds
	}
	asTurn := ports.Turn{UserPrompt: in.Text, SystemPrompt: thread.system, Workdir: thread.cwd}
	for _, path := range in.Images {
		asTurn.Prepared = append(asTurn.Prepared, ports.PreparedAttachment{ImagePath: path})
	}
	input, err := preparedInput(asTurn, s.executor.cfg.Provider == "gemini" || model == "deepseek-flash")
	if err != nil {
		return nil, err
	}
	turn.input = input
	return turn, nil
}

// AcknowledgeTurn releases a queued turn after its identity is durable in the host loop.
func (s *agentServer) AcknowledgeTurn(threadID, turnID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.active
	if turn == nil || turn.thread.id != threadID || turn.id != turnID || turn.ctx.Err() != nil {
		return ports.ErrNoActiveTurn
	}
	if !turn.acked {
		turn.acked = true
		close(turn.ready)
	}
	return nil
}

func (s *agentServer) SteerTurn(ctx context.Context, threadID, turnID string, _ ports.TurnInput) (string, error) {
	if err := s.check(ctx); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if turn := s.active; turn != nil && turn.thread.id == threadID && turn.id == turnID {
		return "", ports.ErrSteerUnsupported
	}
	return "", ports.ErrNoActiveTurn
}

func (s *agentServer) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if turn := s.active; turn != nil && turn.thread.id == threadID && turn.id == turnID {
		turn.cancel()
	}
	return nil
}

// SupportsProtectedWrites reports whether the server requires the host write gate and durable acknowledgment.
func (s *agentServer) SupportsProtectedWrites() bool { return s.acknowledgment }

// ReadInputHistory returns admitted inputs known by this live server without opening a thread.
func (s *agentServer) ReadInputHistory(ctx context.Context, threadID, cwd string) ([]ports.ThreadUserMessage, error) {
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if thread := s.threads[threadID]; thread != nil && thread.cwd == cwd {
		return slices.Clone(thread.messages), nil
	}
	return nil, ports.ErrThreadNotFound
}

func (s *agentServer) UserMessages(ctx context.Context, threadID string) ([]ports.ThreadUserMessage, error) {
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if thread := s.threads[threadID]; thread != nil {
		return slices.Clone(thread.messages), nil
	}
	return nil, ports.ErrThreadNotFound
}

func (s *agentServer) Events() <-chan ports.AgentEvent { return s.events }
func (s *agentServer) Done() <-chan struct{}           { return s.done }

func (s *agentServer) Close() error {
	s.stop()
	<-s.done
	return nil
}

func (s *agentServer) run() {
	defer close(s.done)
	defer close(s.events)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active != nil {
			s.active.cancel()
		}
		select {
		case <-s.queue:
		default:
		}
		s.active, s.threads, s.order = nil, nil, nil
	}()
	for {
		select {
		case <-s.ctx.Done():
			return
		case turn := <-s.queue:
			s.runTurn(turn)
		}
	}
}

func (s *agentServer) runTurn(turn *agentTurn) {
	timer := time.NewTimer(agentAckTimeout)
	defer timer.Stop()
	select {
	case <-turn.ctx.Done():
		s.finish(turn, ports.TurnResult{}, turn.ctx.Err())
	case <-timer.C:
		s.finish(turn, ports.TurnResult{}, context.DeadlineExceeded)
	case <-turn.ready:
		result, err := s.execute(turn)
		s.finish(turn, result, err)
	}
}

func (s *agentServer) execute(turn *agentTurn) (ports.TurnResult, error) {
	if err := turn.ctx.Err(); err != nil {
		return ports.TurnResult{}, err
	}
	lifecycle := &ports.TurnLifecycle{Started: func() {
		s.emit(turn, ports.AgentEvent{Kind: ports.AgentTurnStarted})
		s.emit(turn, ports.AgentEvent{Kind: ports.AgentUserMessageCompleted, ClientMessageID: turn.clientID})
	}}
	base := ports.Turn{Model: turn.model, Effort: turn.effort, SystemPrompt: turn.thread.system, Lifecycle: lifecycle}
	if turn.thread.image {
		base.ImagePrompt = turn.imagePrompt
		return s.executor.runImage(turn.ctx, base, turn.key)
	}
	input := s.contextualInput(turn)
	tools := s.dynamicTools(turn)
	usage := usageAccumulator{value: orch.Usage{Scope: orch.UsageTurnDelta, Model: turn.model, Complete: true}}
	result := ports.TurnResult{Model: turn.model}
	state := &requestState{lifecycle: lifecycle, allowSilence: true}
	ctx := turn.ctx
	if turn.thread.search && turn.model == "deepseek-flash" && len(tools.defs) != 0 {
		tool := s.executor.publicSearchTool(turn.key, &usage, 1, nil)
		if _, exists := tools.defs[tool.name]; exists {
			return result, errTools
		}
		tools.defs[tool.name] = tool
	}
	var err error
	switch s.executor.cfg.Provider {
	case "gemini":
		err = s.executor.runGemini(ctx, turn.key, turn.model, base, input, nil, tools, state, &result, &usage)
	case "deepseek":
		if turn.thread.search && len(tools.defs) == 0 && len(input) == 1 {
			ctx = clipolicy.WithWebSearch(ctx)
		}
		err = s.executor.runDeepSeek(ctx, turn.key, turn.model, base, input, tools, state, &result, &usage)
	}
	if usage.seen {
		result.Usage = &usage.value
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return result, err
}

func (s *agentServer) contextualInput(turn *agentTurn) []content {
	thread := turn.thread
	fingerprint := sha256.Sum256([]byte(turn.key))
	if thread.credential != fingerprint {
		thread.history, thread.historyBytes, thread.credential = nil, 0, fingerprint
	}
	if len(thread.history) == 0 {
		return turn.input
	}
	// History is conversation context. It confers no tool rights and contains
	// neither images, tool responses, nor private provider reasoning.
	history, _ := json.Marshal(thread.history)
	prior := content{text: "Previous turns of this conversation, followed by the current input:\n" + string(history)}
	return append([]content{prior}, turn.input...)
}

func (s *agentServer) dynamicTools(turn *agentTurn) *toolSet {
	tools := &toolSet{
		defs: make(map[string]toolDefinition, len(turn.thread.tools)), seen: make(map[string]bool),
		remaining: ports.MinTurnOutputBytes, remainingCalls: maxToolCalls,
	}
	for _, tool := range turn.thread.tools {
		def := tool.definition
		def.dynamic = func(ctx context.Context, call toolCall) (toolResult, error) {
			return s.dynamicCall(ctx, turn, tool, call)
		}
		tools.defs[def.name] = def
	}
	return tools
}

func (s *agentServer) dynamicCall(ctx context.Context, turn *agentTurn, tool agentTool, call toolCall) (result toolResult, err error) {
	var args any
	if json.Unmarshal(call.arguments, &args) != nil || tool.schema.Validate(args) != nil {
		return toolResult{parts: []content{{text: "Invalid tool arguments"}}, failed: true}, nil
	}
	defer func() {
		if recover() != nil {
			result, err = toolResult{}, errTools
		}
	}()
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentToolCallStarted, Tool: call.name})
	if ctx.Err() != nil {
		return toolResult{}, ctx.Err()
	}
	out := s.toolCalls(ctx, ports.ToolCall{
		ThreadID: turn.thread.id, TurnID: turn.id, CallID: call.id, Tool: call.name, Arguments: call.arguments,
	})
	if out.Success && call.name == loopv1.ToolSay {
		var args loopv1.SayArgs
		if json.Unmarshal(call.arguments, &args) == nil {
			turn.published = append(turn.published, args.Text)
		}
	}
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentToolCallCompleted, Tool: call.name})
	return toolResult{parts: []content{{text: out.Text}}, failed: !out.Success}, nil
}

func (s *agentServer) finish(turn *agentTurn, result ports.TurnResult, err error) {
	defer turn.cancel()
	status, message := "completed", ""
	var kind ports.ErrorKind
	if err != nil {
		status, message = "failed", errProvider.Error()
		if failure, ok := errors.AsType[*ports.ProviderFailure](err); ok {
			kind = failure.Kind
		}
		if errors.Is(err, context.Canceled) {
			status, message = "interrupted", ""
		}
	}
	thread := turn.thread
	s.mu.Lock()
	if result.Usage != nil {
		thread.usage.InputTokens += result.Usage.InputTokens + result.Usage.CachedTokens
		thread.usage.CachedInputTokens += result.Usage.CachedTokens
		thread.usage.OutputTokens += result.Usage.OutputTokens
	}
	total := thread.usage
	if n := len(thread.messages); n != 0 && thread.messages[n-1].TurnID == turn.id {
		thread.messages[n-1].TurnStatus = status
	}
	if !thread.ephemeral && !thread.image {
		switch {
		case len(turn.published) != 0:
			thread.remember(agentExchange{User: turn.user, Answer: strings.Join(turn.published, "\n")})
		case err == nil:
			thread.remember(agentExchange{User: turn.user, Answer: result.RawText})
		}
	}
	s.active = nil
	s.mu.Unlock()
	if result.Usage != nil {
		s.emit(turn, ports.AgentEvent{Kind: ports.AgentTokenUsage, Usage: &total})
	}
	if err == nil && strings.TrimSpace(result.RawText) != "" {
		s.emit(turn, ports.AgentEvent{Kind: ports.AgentMessageCompleted, Text: result.RawText})
	}
	if err == nil && len(result.GeneratedImage) != 0 {
		s.emit(turn, ports.AgentEvent{Kind: ports.AgentImageCompleted, Image: result.GeneratedImage})
	}
	s.emit(turn, ports.AgentEvent{Kind: ports.AgentTurnCompleted, Status: status, Error: message, ErrorKind: kind})
}

func (t *agentThread) remember(exchange agentExchange) {
	size := len(exchange.User) + len(exchange.Answer)
	if size > agentHistoryBytes {
		t.history, t.historyBytes = nil, 0
		return
	}
	t.history = append(t.history, exchange)
	t.historyBytes += size
	for t.historyBytes > agentHistoryBytes || len(t.history) > 32 {
		t.historyBytes -= len(t.history[0].User) + len(t.history[0].Answer)
		t.history[0] = agentExchange{}
		t.history = t.history[1:]
	}
}

func (s *agentServer) emit(turn *agentTurn, event ports.AgentEvent) {
	event.ThreadID, event.TurnID, event.At = turn.thread.id, turn.id, time.Now()
	select {
	case s.events <- event:
	case <-s.ctx.Done():
	}
}
