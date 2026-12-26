package claudesession

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

const (
	// writeTimeout bounds one write to the stdin of a process; a write that does not finish kills the process.
	writeTimeout = 10 * time.Second
	// controlTimeout bounds the wait for the answer to one control request.
	controlTimeout = 10 * time.Second
	// maxToolNameLen bounds the name of a dynamic tool.
	maxToolNameLen      = 64
	missingSessionLine  = "No conversation found with session ID: "
	errUnconfirmedInput = "claude process exited with unconfirmed inputs"
)

var (
	errResumeRefused  = errors.New("claude session refused the resume")
	errResumeMissing  = fmt.Errorf("%w: claude session is missing", ports.ErrThreadNotFound)
	errProcessExited  = errors.New("claude process exited")
	errProcessDown    = errors.New("claude thread process is not running")
	errTurnRunning    = errors.New("claude turn already running")
	errDuplicateInput = errors.New("claude input id already written or delivered")
	errWriteFailed    = errors.New("claude stdin write failed")
	errWriteTimeout   = errors.New("claude input write timed out")
	errControlTimeout = errors.New("claude control request timed out")
	errControlFailed  = errors.New("claude control request failed")
)

type spawnRefusal struct{ cause error }

// Error returns a fixed diagnostic for a refused process start.
func (spawnRefusal) Error() string { return "claude process start refused by preflight" }

// Unwrap exposes the refusal class and original cause.
func (e spawnRefusal) Unwrap() []error { return []error{ports.ErrNotStarted, e.cause} }

// process owns one generation of a thread's CLI. The thread mutex guards closing, resuming and resumeErr.
type process struct {
	sess             ports.Session
	cancel           context.CancelFunc
	done             chan struct{}
	killOnce         sync.Once
	closing          bool
	resuming         bool
	resumeErr        error
	observeWorkFrame func(provider, kind, requestID, inputID, turnID string, ordinal int64)
	ordinal          int64
}

func (p *process) kill() {
	p.killOnce.Do(func() {
		p.cancel()
		p.sess.Kill()
	})
}

// SupportsProtectedWrites reports whether the runner can pass a private prompt pipe to Claude.
func (s *server) SupportsProtectedWrites() bool {
	if s.loginBind == "claude" {
		return true
	}
	_, ok := s.sessions.(interface {
		StartWithFiles(context.Context, ports.Process, []*os.File) (ports.Session, error)
	})
	return ok
}

// spawn attaches a CLI to t. Close waits for startup, process reap and reader drain. The caller holds the spawn gate.
func (s *server) spawn(ctx context.Context, t *thread, spec ports.ThreadSpec, resume bool) (*process, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ports.ErrServerExited
	}
	s.procs.Add(1)
	s.mu.Unlock()
	started := false
	defer func() {
		if !started {
			s.procs.Done()
		}
	}()

	guard, protected := ctx.(interface {
		LoopWrite(string, int, func(time.Time) (int, error)) error
	})
	isolated := s.loginBind == "claude"
	if isolated && !protected {
		return nil, errors.New("isolated Claude requires a protected prompt")
	}
	var promptRead, promptWrite *os.File
	var promptPath string
	if protected {
		if spec.BaseInstructions == "" {
			return nil, errors.New("protected Claude session has no system prompt")
		}
		var err error
		if isolated {
			promptPath, err = s.promptFIFO(t.id)
			if err != nil {
				return nil, err
			}
			defer func() { _ = os.Remove(promptPath) }()
		} else {
			promptRead, promptWrite, err = os.Pipe()
			if err != nil {
				return nil, err
			}
			defer func() { _ = promptRead.Close(); _ = promptWrite.Close() }()
			promptPath = "/dev/fd/3"
		}
	}
	argv, err := s.argv(t, spec, resume, promptPath)
	if err != nil {
		return nil, err
	}
	handler, err := s.newHandler(t, spec)
	if err != nil {
		return nil, err
	}
	if spec.Hands && (s.executable.Path != s.bin || s.executable.Digest == "" || s.executable.LauncherTarget != "" || isolated) {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("claude hands requires a pinned local executable"))
	}
	cwd := s.workingDir(spec)
	bearer := s.token
	if protected {
		bearer = rand.Text()
		raw, err := s.mcpConfig(t.id, bearer)
		if err != nil {
			return nil, err
		}
		if err := writeSecret(t.configPath, raw); err != nil {
			return nil, err
		}
	}

	if isolated {
		if err := os.Chmod(t.configPath, 0o640); err != nil { //nolint:gosec // read access for the isolated agent group inside this unit
			return nil, err
		}
		if err := os.Chmod(s.privDir, 0o750); err != nil { //nolint:gosec // group traversal inside the isolated session
			return nil, err
		}
	}

	t.mu.Lock()
	t.spec = spec
	t.cwd = cwd
	t.handler, t.bearer, t.protected = handler, bearer, protected
	t.mu.Unlock()

	procCtx, cancel := context.WithCancel(s.stop)
	stopStart := context.AfterFunc(ctx, cancel)
	if err := s.checkBeforeSpawn(ctx, spec.Hands); err != nil {
		stopStart()
		cancel()
		return nil, err
	}
	env := s.env
	if spec.Hands {
		env = withHandsEnvironment(env)
	}
	if disabled, _ := spec.Config["disable_auto_compact"].(bool); disabled {
		env = append(slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
			return strings.HasPrefix(entry, "DISABLE_AUTO_COMPACT=")
		}), "DISABLE_AUTO_COMPACT=1")
	}
	proc := ports.Process{
		Executable: s.executable,
		Principal:  s.principal,
		LoginBind:  s.loginBind, LauncherTurn: s.launcherTurn, Journals: s.journals,
		Argv:         argv,
		Env:          env,
		Dir:          cwd,
		MaxOutput:    maxOutput,
		MaxLineBytes: maxLine,
		Grace:        s.grace,
	}
	if spec.Hands {
		proc.WorkspaceCLI = s.executable
	}
	runner, inheritsFiles := s.sessions.(interface {
		StartWithFiles(context.Context, ports.Process, []*os.File) (ports.Session, error)
	})
	if promptRead != nil && !inheritsFiles && !spec.Hands {
		stopStart()
		cancel()
		return nil, errors.New("claude runner cannot inherit the system prompt pipe")
	}
	s.mu.Lock()
	s.spawned = true
	s.mu.Unlock()
	var sess ports.Session
	start := func() error {
		var startErr error
		switch {
		case spec.Hands:
			var files []*os.File
			if promptRead != nil {
				files = []*os.File{promptRead}
			}
			sess, startErr = s.startTracked(procCtx, proc, files)
		case promptRead != nil:
			sess, startErr = runner.StartWithFiles(procCtx, proc, []*os.File{promptRead})
			_ = promptRead.Close()
		default:
			sess, startErr = s.sessions.Start(procCtx, proc)
		}
		return startErr
	}
	if owner, ok := ctx.(interface{ RunWorkSpawn(func() error) error }); ok {
		err = owner.RunWorkSpawn(start)
	} else {
		err = start()
	}
	stopStart()
	if err != nil {
		cancel()
		if sess != nil {
			sess.Kill()
			return nil, errors.Join(err, sess.Wait())
		}
		if err := s.open(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errors.Join(ports.ErrNotStarted, errors.New("claude process did not start"))
	}
	p := &process{sess: sess, cancel: cancel, done: make(chan struct{}), resuming: resume}
	if owner, ok := ctx.(interface {
		ObserveWorkFrame(provider, kind, requestID, inputID, turnID string, ordinal int64)
	}); ok {
		p.observeWorkFrame = owner.ObserveWorkFrame
	}
	t.mu.Lock()
	t.proc = p
	t.mu.Unlock()
	started = true
	readerDone := make(chan struct{})
	go s.readLoop(t, p, readerDone)
	go s.waitLoop(t, p, readerDone)
	if protected {
		if isolated {
			promptWrite, err = waitPromptReader(ctx, p.done, promptPath)
			if err != nil {
				t.stopProcess(p)
				return nil, err
			}
			defer func() { _ = promptWrite.Close() }()
		}
		operation := loopv1.WriteThreadStart
		if resume {
			operation = loopv1.WriteThreadResume
		}
		err := guard.LoopWrite(operation, len(spec.BaseInstructions), func(deadline time.Time) (int, error) {
			if !time.Now().Before(deadline) {
				return 0, context.DeadlineExceeded
			}
			if err := promptWrite.SetWriteDeadline(deadline); err != nil {
				return 0, err
			}
			n, err := io.WriteString(promptWrite, spec.BaseInstructions)
			if err != nil {
				return n, err
			}
			if !time.Now().Before(deadline) {
				return n, context.DeadlineExceeded
			}
			return n, promptWrite.Close()
		})
		if err != nil {
			t.stopProcess(p)
			return nil, err
		}
	}
	if err := s.open(); err != nil {
		t.stopProcess(p)
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		t.stopProcess(p)
		return nil, err
	}
	return p, nil
}

func (s *server) checkBeforeSpawn(ctx context.Context, hands bool) error {
	if err := s.open(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !hands && s.beforeSpawn == nil {
		return nil
	}
	checkCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.stop, cancel)
	defer cancel()
	defer stop()
	if s.beforeSpawn != nil {
		if err := s.beforeSpawn(checkCtx); err != nil {
			return spawnRefusal{cause: err}
		}
	}
	if hands {
		if s.beforeHandsSpawn == nil {
			return spawnRefusal{cause: errors.New("claude hands policy check is unavailable")}
		}
		if err := s.beforeHandsSpawn(checkCtx); err != nil {
			return spawnRefusal{cause: err}
		}
	}
	if err := s.open(); err != nil {
		return err
	}
	return ctx.Err()
}

// argv builds the command line of the process of t (argv[0] is the binary). Dynamic tools are allowed by their MCP names; the
// settings of the host come before the thread's own flags; a new session takes --session-id, a resumed one --resume.
func (s *server) argv(t *thread, spec ports.ThreadSpec, resume bool, protectedPrompt string) ([]string, error) {
	native := ""
	if spec.Config["web_search"] == "live" {
		native = "WebSearch"
	}
	tools := native
	if spec.Hands {
		tools = nativeTools
	}
	args := []string{
		s.bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--replay-user-messages", "--tools", tools, "--strict-mcp-config", "--mcp-config", t.configPath,
	}
	if spec.Hands {
		profile, err := s.handsArgs(t)
		if err != nil {
			return nil, err
		}
		args = append(args, profile...)
		native = ""
	} else {
		args = append(args, "--permission-mode", "dontAsk")
	}
	if len(spec.DynamicTools) > 0 || native != "" {
		allowed := make([]string, 0, len(spec.DynamicTools)+1)
		if native != "" {
			allowed = append(allowed, native)
		}
		for _, d := range spec.DynamicTools {
			allowed = append(allowed, toolPrefix+d.Name)
		}
		args = append(args, "--allowedTools", strings.Join(allowed, ","))
	}
	if !spec.Hands {
		args = append(args, s.settings...)
	}
	if spec.Model != "" {
		args = append(args, "--model", spec.Model)
	}
	if spec.Effort != "" {
		args = append(args, "--effort", spec.Effort)
	}
	if protectedPrompt != "" {
		args = append(args, "--system-prompt-file", protectedPrompt)
	} else if spec.BaseInstructions != "" {
		path := s.promptPath(t.id)
		if err := writeSecret(path, []byte(spec.BaseInstructions)); err != nil {
			return nil, err
		}
		args = append(args, "--system-prompt-file", path)
	}
	if resume {
		args = append(args, "--resume", t.id)
	} else {
		args = append(args, "--session-id", t.id)
	}
	if spec.Ephemeral {
		args = append(args, "--no-session-persistence")
	}
	return args, nil
}

// writeSecret writes one private file of the server: mode 0600, created or truncated.
func writeSecret(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // G304: the path lies in the private directory of the server and names a thread id the host checked.
	if err != nil {
		return errors.New("claude session file is not writable")
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return errors.New("claude session file is not writable")
	}
	if err := f.Close(); err != nil {
		return errors.New("claude session file is not writable")
	}
	return nil
}

// readLoop reduces the stdout lines of one process until it ends; then it ends the process, since a process without stdout can
// no longer be read.
func (s *server) readLoop(t *thread, p *process, readerDone chan<- struct{}) {
	defer close(readerDone)
	for line := range p.sess.Lines() {
		t.handleLine(s, p, line)
	}
	p.kill()
}

// waitLoop reports the exit of one process once its reader consumed every line it wrote.
func (s *server) waitLoop(t *thread, p *process, readerDone <-chan struct{}) {
	defer s.procs.Done()
	_ = p.sess.Wait()
	<-readerDone
	t.exit(s, p)
}

// exit fails any open turn. Pending inputs make it lost because delivery is unconfirmed.
func (t *thread) exit(s *server, p *process) {
	t.mu.Lock()
	defer t.mu.Unlock()
	defer close(p.done)
	t.proc = nil
	if t.protected {
		t.handler, t.bearer = nil, ""
	}
	for _, control := range t.controls {
		control.reply <- errControlFailed
	}
	clear(t.controls)
	if t.activeTurn != "" {
		ev := ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: t.id, TurnID: t.activeTurn}
		ev.Status, ev.Error, ev.ErrorKind = "failed", errProcessExited.Error(), ports.ErrorKindProgramEnded
		if len(t.pending) > 0 {
			ev.Status, ev.Error, ev.ErrorKind = "lost", errUnconfirmedInput, ""
		}
		s.emit(ev)
		t.clearTurn()
	}
	for _, pending := range t.pending {
		delete(t.written, pending.uuid)
	}
	t.pending = nil
}

func (t *thread) stopProcess(p *process) {
	t.mu.Lock()
	p.closing = true
	t.mu.Unlock()
	p.kill()
	<-p.done
}

// startWrite admits one line while the caller still holds both the turn and writer locks.
func (p *process) startWrite(line string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- p.sess.Write(line) }()
	return done
}

// awaitWrite holds the caller's writer admission until the write finishes or its process has been stopped and reaped.
func (t *thread) awaitWrite(ctx context.Context, p *process, done <-chan error) error {
	timer := time.NewTimer(writeTimeout)
	defer timer.Stop()
	var err error
	select {
	case writeErr := <-done:
		if writeErr == nil {
			return nil
		}
		err = errWriteFailed
	case <-ctx.Done():
		err = ctx.Err()
	case <-p.done:
		err = errProcessExited
	case <-timer.C:
		err = errWriteTimeout
	}
	t.stopProcess(p)
	if errors.Is(p.resumeErr, ports.ErrThreadNotFound) {
		return p.resumeErr
	}
	return err
}

// handleLine reduces one stdout line of the process of t. The lines of one process are handled one at a time under mu, so the
// events of the thread keep the order the process wrote them. Lines that carry nothing the host acts on are ignored.
func (t *thread) handleLine(s *server, p *process, raw string) {
	if strings.TrimSpace(raw) == missingSessionLine+t.id {
		t.mu.Lock()
		defer t.mu.Unlock()
		if p.resuming {
			p.resumeErr = errResumeMissing
			t.resumeMissing = true
		}
		return
	}
	var line outLine
	if json.Unmarshal([]byte(raw), &line) != nil || line.Type == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p.ordinal++
	if p.observeWorkFrame != nil {
		kind := line.Type
		if line.Type == "command_lifecycle" && line.State == "started" {
			kind = "command_lifecycle:started"
		}
		p.observeWorkFrame("claude", kind, "", line.CommandUUID, t.activeTurn, p.ordinal)
	}
	subagent := t.spec.Hands && line.ParentToolUseID != ""
	if subagent {
		switch line.Type {
		case "assistant":
			t.assistant(s, line.Message, line.ParentToolUseID)
		case "user":
			t.toolResults(s, line.Message)
		}
		return
	}
	switch line.Type {
	case "command_lifecycle":
		if line.State == "started" {
			t.inputStarted(s, p, line.CommandUUID)
		}
	case "rate_limit_event":
		t.noteRefusal(line)
	case "assistant":
		// The CLI words a refusal of the provider as an answer of the model: it is the reason of the turn, not a text for the person.
		if !t.noteRefusal(line) {
			t.assistant(s, line.Message, "")
		}
	case "user":
		t.toolResults(s, line.Message)
	case "result":
		if p.resuming && t.activeTurn == "" && p.resumeErr == nil {
			p.resumeErr = errResumeRefused
		}
		t.result(s, line)
	case "control_response":
		t.control(line.Response)
	}
}

// inputStarted reports that the model reached the input uuid: the turn starts with its first started input, and the input becomes
// part of the turn. The caller holds mu.
func (t *thread) inputStarted(s *server, proc *process, uuid string) {
	i := slices.IndexFunc(t.pending, func(p pendingInput) bool { return p.uuid == uuid })
	if i < 0 {
		return
	}
	p := t.pending[i]
	t.pending = slices.Delete(t.pending, i, i+1)
	proc.resuming = false
	if t.activeTurn == p.turnID && !t.turnStarted {
		t.turnStarted = true
		t.signalToolChange()
		s.emit(ports.AgentEvent{Kind: ports.AgentTurnStarted, ThreadID: t.id, TurnID: p.turnID})
	}
	s.emit(ports.AgentEvent{Kind: ports.AgentUserMessageCompleted, ThreadID: t.id, TurnID: p.turnID, ClientMessageID: uuid})
}

// assistant remembers the first sighting of each tool-use ID for the lifetime of the thread, including across CLI restarts.
// The caller holds mu.
func (t *thread) assistant(s *server, raw json.RawMessage, parent string) {
	var m struct {
		Content []outBlock `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	for _, b := range m.Content {
		switch b.Type {
		case "text":
			if parent == "" && t.activeTurn != "" && b.Text != "" {
				s.emit(ports.AgentEvent{Kind: ports.AgentMessageCompleted, ThreadID: t.id, TurnID: t.activeTurn, Text: b.Text})
			}
		case "tool_use":
			if b.ID == "" {
				continue
			}
			if _, seen := t.toolUses[b.ID]; seen {
				continue
			}
			use := toolUse{name: b.Name, parent: parent}
			if t.activeTurn != "" {
				use.turn = t.turnSerial
			}
			t.toolUses[b.ID] = use
			if use.name == "WebSearch" || use.name == "WebFetch" {
				t.searched = true
				if use.turn != 0 {
					t.searchedTurn = t.activeTurn
				}
			}
			if use.turn != 0 {
				if t.spec.Hands && use.name == "Agent" {
					t.activeAgents++
				}
				t.signalToolChange()
				if use.parent == "" {
					s.emit(ports.AgentEvent{Kind: ports.AgentToolCallStarted, ThreadID: t.id, TurnID: t.activeTurn, Tool: toolName(use.name)})
				}
			}
		}
	}
}

// toolResults reports each tool result of a user line as a completed tool call, named by its tool use. The caller holds mu.
func (t *thread) toolResults(s *server, raw json.RawMessage) {
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	var blocks []outBlock
	if json.Unmarshal(m.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_result" || b.ToolUseID == "" {
			continue
		}
		use, ok := t.toolUses[b.ToolUseID]
		if !ok || use.result || t.activeTurn == "" || use.turn != t.turnSerial {
			continue
		}
		use.result = true
		t.toolUses[b.ToolUseID] = use
		if t.spec.Hands && use.name == "Agent" {
			t.activeAgents--
			t.signalToolChange()
		}
		if t.spec.Hands && !b.IsError && nativeClass(use.name) != "" {
			approval := t.nativeApprovals[b.ToolUseID]
			if !approval.allowed || approval.tool != use.name {
				s.treesEnding.Store(true)
				s.emit(ports.AgentEvent{Kind: ports.AgentNativeUnasked, ThreadID: t.id, TurnID: t.activeTurn, Tool: use.name})
			}
		}
		if use.parent != "" {
			continue
		}
		status := "completed"
		if b.IsError {
			status = "failed"
		}
		s.emit(ports.AgentEvent{Kind: ports.AgentToolCallCompleted, ThreadID: t.id, TurnID: t.activeTurn, Tool: toolName(use.name), Status: status})
	}
}

// result adds the usage of one result to the thread's total and reports the total. The turn ends with this result unless an input
// is still pending: Claude Code then runs that input as its next turn, under the same turn id. The caller holds mu.
func (t *thread) result(s *server, line outLine) {
	var u resultUsage
	if len(line.Usage) > 0 && json.Unmarshal(line.Usage, &u) == nil {
		t.usage.InputTokens += u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
		t.usage.CachedInputTokens += u.CacheReadInputTokens
		t.usage.OutputTokens += u.OutputTokens
	}
	total := t.usage
	s.emit(ports.AgentEvent{Kind: ports.AgentTokenUsage, ThreadID: t.id, TurnID: t.activeTurn, Usage: &total})
	if t.activeTurn == "" {
		return
	}
	failed := line.Subtype != "success" || line.IsError
	if len(t.pending) > 0 {
		// The next input goes on under the same turn: an answer to it must not pass a refusal of this one for success.
		if failed && !t.interrupted {
			t.failedInput = resultError(line.Subtype)
		}
		return
	}
	ev := ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: t.id, TurnID: t.activeTurn}
	switch {
	case t.interrupted && failed:
		ev.Status = "interrupted"
	case failed || t.failedInput != "":
		ev.Status = "failed"
		ev.Error = t.failedInput
		if failed {
			ev.Error = resultError(line.Subtype)
		}
		ev.ErrorKind, ev.LimitUntil = t.refusal, t.limitUntil
	default:
		ev.Status = "completed"
	}
	s.emit(ev)
	t.clearTurn()
}

// resultError maps known Claude SDK result subtypes to fixed diagnostics.
func resultError(subtype string) string {
	switch subtype {
	case "error_during_execution":
		return "claude execution failed"
	case "error_max_turns":
		return "claude turn limit reached"
	case "error_max_budget_usd":
		return "claude budget limit reached"
	case "error_max_structured_output_retries":
		return "claude structured output retry limit reached"
	default:
		return "claude result failed"
	}
}

// control delivers the answer to a control request by its id. The caller holds mu.
func (t *thread) control(raw json.RawMessage) {
	var r struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	control, ok := t.controls[r.RequestID]
	if !ok {
		return
	}
	delete(t.controls, r.RequestID)
	var err error
	if r.Subtype == "success" {
		if !control.greeting && t.activeTurn == control.turnID {
			t.interrupted = true
		}
	} else {
		err = errControlFailed
	}
	control.reply <- err
}

// toolName strips the prefix of this server's MCP tools; a tool of another server keeps its full name.
func toolName(name string) string {
	if rest, ok := strings.CutPrefix(name, toolPrefix); ok {
		return rest
	}
	return name
}
