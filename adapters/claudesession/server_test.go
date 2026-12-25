package claudesession

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// harness is one launched server over a fake runner, with a working directory and a Claude config directory of its own.
type harness struct {
	t      *testing.T
	runner *fakeRunner
	srv    *server
	env    []string
	cwd    string
	cfgDir string

	mu     sync.Mutex
	calls  []ports.ToolCall
	result ports.ToolResult
}

// newHarness launches a server whose resume window is window.
func newHarness(t *testing.T, window time.Duration) *harness {
	t.Helper()
	return newHarnessWithConfig(t, Config{Grace: time.Second, ResumeWindow: window})
}

func newHarnessWithConfig(t *testing.T, cfg Config) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{
		t:      t,
		runner: &fakeRunner{},
		cwd:    filepath.Join(root, "work"),
		cfgDir: filepath.Join(root, "claude-config"),
		result: ports.ToolResult{Success: true, Text: "ok"},
	}
	if err := os.Mkdir(h.cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Sessions = h.runner
	launcher, err := NewLauncher(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.env = []string{"HOME=" + root, "CLAUDE_CONFIG_DIR=" + h.cfgDir, "PATH=/usr/bin:/bin"}
	spec := ports.AgentServerSpec{
		Bin:       "/fake/bin/claude",
		Env:       h.env,
		Dir:       root,
		Principal: "principal-1",
		Settings:  []string{"--setting-sources", "", "--settings", "/fake/profile.json"},
		ToolCalls: h.toolCall,
	}
	dir, err := os.MkdirTemp(root, dirPrefix)
	if err != nil {
		t.Fatal(err)
	}
	h.srv = newServer(launcher.cfg, spec, dir, &fakeListener{done: make(chan struct{})}, "test-token")
	t.Cleanup(func() { closeWithinTest(t, h.srv) })
	return h
}

// toolCall is the host's handler of the dynamic tools: it records the call and answers with h.result.
func (h *harness) toolCall(_ context.Context, call ports.ToolCall) ports.ToolResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
	return h.result
}

// toolCalls returns the calls the handler received.
func (h *harness) toolCalls() []ports.ToolCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ports.ToolCall(nil), h.calls...)
}

// startThread opens a thread in the harness working directory.
func (h *harness) startThread() string {
	h.t.Helper()
	id, err := h.srv.StartThread(context.Background(), ports.ThreadSpec{Cwd: h.cwd})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// startTurn starts a turn whose input is text under the client id uuid.
func (h *harness) startTurn(id, uuid, text string) {
	h.t.Helper()
	if _, err := h.srv.StartTurn(context.Background(), id, ports.TurnInput{ClientMessageID: uuid, Text: text}); err != nil {
		h.t.Fatal(err)
	}
}

// journalFile is the journal path of thread id under the working directory cwd, created with its directory.
func (h *harness) journalFile(cwd, id string) string {
	h.t.Helper()
	resolved, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		h.t.Fatal(err)
	}
	dir := filepath.Join(h.cfgDir, "projects", escapeCwd(resolved))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	return filepath.Join(dir, id+".jsonl")
}

// argsHave reports whether argv carries flag.
func argsHave(argv []string, flag string) bool {
	return slices.Contains(argv, flag)
}

// valueOf returns the argument after flag, or fails the test.
func valueOf(t *testing.T, argv []string, flag string) string {
	t.Helper()
	i := slices.Index(argv, flag)
	if i < 0 || i+1 >= len(argv) {
		t.Fatalf("argv has no %s value: %v", flag, argv)
	}
	return argv[i+1]
}

// requirePair fails unless argv carries flag followed by value.
func requirePair(t *testing.T, argv []string, flag, value string) {
	t.Helper()
	if i := slices.Index(argv, flag); i < 0 || i+1 >= len(argv) || argv[i+1] != value {
		t.Fatalf("argv lacks %s %q: %v", flag, value, argv)
	}
}

// requireMode fails unless path has exactly the permission bits mode.
func requireMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != mode {
		t.Fatalf("%s mode %o, want %o", filepath.Base(path), got, mode)
	}
}

// nextEventKind fails unless the next event is of kind and returns it.
func nextEventKind(t *testing.T, ch <-chan ports.AgentEvent, kind ports.AgentEventKind) ports.AgentEvent {
	t.Helper()
	ev := nextEvent(t, ch)
	if ev.Kind != kind {
		t.Fatalf("event %s, want %s", ev.Kind, kind)
	}
	return ev
}

func TestStartThreadArgv(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id, err := h.srv.StartThread(context.Background(), ports.ThreadSpec{
		Cwd:              h.cwd,
		BaseInstructions: "be brief",
		Model:            "model-x",
		Effort:           "high",
		DynamicTools:     []ports.DynamicTool{{Name: "say", Description: "speak"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := h.runner.process(t, 0)
	args := p.Argv
	if args[0] != "/fake/bin/claude" {
		t.Fatalf("binary %q", args[0])
	}
	for _, pair := range [][2]string{
		{"--input-format", "stream-json"},
		{"--output-format", "stream-json"},
		{"--tools", ""},
		{"--allowedTools", "mcp__breans_loop__say"},
		{"--permission-mode", "dontAsk"},
		{"--setting-sources", ""},
		{"--settings", "/fake/profile.json"},
		{"--model", "model-x"},
		{"--effort", "high"},
		{"--session-id", id},
	} {
		requirePair(t, args, pair[0], pair[1])
	}
	for _, flag := range []string{"-p", "--verbose", "--replay-user-messages", "--strict-mcp-config"} {
		if !argsHave(args, flag) {
			t.Fatalf("argv lacks %s: %v", flag, args)
		}
	}
	if argsHave(args, "--resume") || argsHave(args, "--no-session-persistence") {
		t.Fatalf("new persistent session has resume or ephemeral flags: %v", args)
	}
	prompt := valueOf(t, args, "--system-prompt-file")
	if raw, err := os.ReadFile(prompt); err != nil || string(raw) != "be brief" {
		t.Fatalf("system prompt file: %q %v", raw, err)
	}
	requireMode(t, prompt, 0o600)
	cfgPath := valueOf(t, args, "--mcp-config")
	requireMode(t, cfgPath, 0o600)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		McpServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	entry := cfg.McpServers["breans_loop"]
	if entry.Type != "http" || entry.URL != "http://"+h.srv.listener.Addr().String()+"/t/"+id {
		t.Fatalf("mcp entry %+v", entry)
	}
	if entry.Headers["Authorization"] != "Bearer "+h.srv.token {
		t.Fatal("mcp config lacks the bearer token")
	}
	requireMode(t, h.srv.privDir, 0o700)
	if p.Dir != h.cwd || p.Principal != "principal-1" || p.MaxLineBytes != 16<<20 || p.Grace != time.Second || !slices.Equal(p.Env, h.env) {
		t.Fatalf("process spec %+v", p)
	}
	if _, err := h.srv.StartThread(context.Background(), ports.ThreadSpec{Cwd: h.cwd, Ephemeral: true}); err != nil {
		t.Fatal(err)
	}
	if !argsHave(h.runner.process(t, 1).Argv, "--no-session-persistence") {
		t.Fatal("ephemeral thread lacks --no-session-persistence")
	}
}

func TestTurnLifecycle(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	turn, err := h.srv.StartTurn(context.Background(), id, ports.TurnInput{ClientMessageID: "u1", Text: "hi"})
	if err != nil || turn != "u1" {
		t.Fatalf("StartTurn = %q, %v", turn, err)
	}
	f := h.runner.session(t, 0)
	var in struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if w := f.written(); len(w) != 1 || json.Unmarshal([]byte(w[0]), &in) != nil || in.Type != "user" || in.UUID != "u1" || in.Message.Content[0].Text != "hi" {
		t.Fatalf("written input %v", w)
	}
	f.send(lifecycle("u1", "queued"))
	f.send(lifecycle("u1", "started"))
	f.send(map[string]any{"type": "system", "subtype": "init", "session_id": id})
	f.send(assistantText("hello"))
	f.send(assistantTool("toolu_1", "mcp__breans_loop__say"))
	f.send(toolResultLine("toolu_1", false))
	f.send(assistantText("after"))
	f.send(resultLine("success", false, 10, 5, 2, 7))
	evs := untilCompleted(t, h.srv.Events())
	want := []ports.AgentEventKind{
		ports.AgentTurnStarted, ports.AgentUserMessageCompleted, ports.AgentMessageCompleted, ports.AgentToolCallStarted,
		ports.AgentToolCallCompleted, ports.AgentMessageCompleted, ports.AgentTokenUsage, ports.AgentTurnCompleted,
	}
	if got := kindsOf(evs); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if evs[1].ClientMessageID != "u1" || evs[2].Text != "hello" || evs[3].Tool != "say" || evs[4].Tool != "say" || evs[4].Status != "completed" || evs[5].Text != "after" {
		t.Fatalf("event contents %+v", evs)
	}
	if u := evs[6].Usage; u == nil || *u != (ports.AgentUsage{InputTokens: 17, CachedInputTokens: 5, OutputTokens: 7}) {
		t.Fatalf("usage %+v", evs[6].Usage)
	}
	if last := evs[7]; last.Status != "completed" || last.TurnID != "u1" || last.ThreadID != id {
		t.Fatalf("turn end %+v", last)
	}
}

func TestSteerJoinsRunningTurn(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	nextEventKind(t, h.srv.Events(), ports.AgentTurnStarted)
	nextEventKind(t, h.srv.Events(), ports.AgentUserMessageCompleted)
	turn, err := h.srv.SteerTurn(context.Background(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "two"})
	if err != nil || turn != "u1" {
		t.Fatalf("SteerTurn = %q, %v", turn, err)
	}
	f.send(lifecycle("u2", "started"))
	steered := nextEventKind(t, h.srv.Events(), ports.AgentUserMessageCompleted)
	if steered.TurnID != "u1" || steered.ClientMessageID != "u2" {
		t.Fatalf("steered input %+v", steered)
	}
	f.send(assistantText("answer"))
	f.send(resultLine("success", false, 1, 0, 0, 1))
	evs := untilCompleted(t, h.srv.Events())
	ends := 0
	for _, ev := range evs {
		if ev.Kind == ports.AgentTurnCompleted {
			ends++
			if ev.Status != "completed" || ev.TurnID != "u1" {
				t.Fatalf("turn end %+v", ev)
			}
		}
	}
	if ends != 1 {
		t.Fatalf("turn ends %d, want 1", ends)
	}
}

func TestSteerAfterResultIsRefused(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	f.send(resultLine("success", false, 1, 0, 0, 1))
	untilCompleted(t, h.srv.Events())
	_, err := h.srv.SteerTurn(context.Background(), id, "u1", ports.TurnInput{
		ClientMessageID: "u3", Images: []string{filepath.Join(h.cwd, "missing.png")},
	})
	if !errors.Is(err, ports.ErrNoActiveTurn) {
		t.Fatalf("SteerTurn after the result: %v", err)
	}
	if n := len(f.written()); n != 1 {
		t.Fatalf("refused steer was written: %d lines", n)
	}
}

func TestUnstartedInputKeepsTurnOpen(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	nextEventKind(t, h.srv.Events(), ports.AgentTurnStarted)
	nextEventKind(t, h.srv.Events(), ports.AgentUserMessageCompleted)
	if _, err := h.srv.SteerTurn(context.Background(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "two"}); err != nil {
		t.Fatal(err)
	}
	f.send(resultLine("success", false, 1, 0, 0, 1))
	nextEventKind(t, h.srv.Events(), ports.AgentTokenUsage)
	deadline := time.After(150 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case ev := <-h.srv.Events():
			if ev.Kind == ports.AgentTurnCompleted {
				t.Fatal("turn ended while an input it wrote had not started")
			}
		case <-deadline:
			waiting = false
		}
	}
	f.send(lifecycle("u2", "started"))
	f.send(resultLine("success", false, 1, 0, 0, 1))
	evs := untilCompleted(t, h.srv.Events())
	if last := evs[len(evs)-1]; last.Kind != ports.AgentTurnCompleted || last.TurnID != "u1" {
		t.Fatalf("second result did not end the turn: %+v", last)
	}
}

func TestInterruptEndsTurnAsInterrupted(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	if err := h.srv.InterruptTurn(context.Background(), id, "u1"); err != nil {
		t.Fatal(err)
	}
	sent := f.written()
	last := sent[len(sent)-1]
	if !strings.Contains(last, `"control_request"`) || !strings.Contains(last, `"subtype":"interrupt"`) {
		t.Fatalf("interrupt line %s", last)
	}
	before := len(sent)
	if err := h.srv.InterruptTurn(context.Background(), id, "other"); err != nil || len(f.written()) != before {
		t.Fatalf("interrupt of a turn that is not running wrote or failed: %v", err)
	}
	f.send(resultLine("error_during_execution", true, 1, 0, 0, 1))
	evs := untilCompleted(t, h.srv.Events())
	if end := evs[len(evs)-1]; end.Status != "interrupted" || end.Error != "" {
		t.Fatalf("interrupted turn ended %+v", end)
	}
}

func TestInterruptRefusedKeepsTurn(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	h.runner.setInterruptFails(true)
	if err := h.srv.InterruptTurn(context.Background(), id, "u1"); err == nil {
		t.Fatal("refused interrupt returned nil")
	}
	f.send(resultLine("success", false, 1, 0, 0, 1))
	evs := untilCompleted(t, h.srv.Events())
	if end := evs[len(evs)-1]; end.Status != "completed" {
		t.Fatalf("turn after a refused interrupt ended %+v", end)
	}
}

func TestResumeMissingSessionIsNotFound(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	h.runner.onStart = func(f *fakeSession, p ports.Process) {
		if argsHave(p.Argv, "--resume") {
			f.send(resultLine("error_during_execution", true, 0, 0, 0, 0))
			f.die()
		}
	}
	id := "11111111-2222-4333-8444-555555555555"
	err := h.srv.ResumeThread(context.Background(), id, ports.ThreadSpec{Cwd: h.cwd})
	if !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("ResumeThread of a missing session: %v", err)
	}
	if h.runner.count() != 0 {
		t.Fatal("resume without a journal spawned a process")
	}
	if _, err := h.srv.StartTurn(context.Background(), id, ports.TurnInput{ClientMessageID: "u1", Text: "x"}); !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("StartTurn on the dropped thread: %v", err)
	}
}

func TestResumeRefusalWithJournalIsPlainError(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	h.runner.onStart = func(f *fakeSession, p ports.Process) {
		if argsHave(p.Argv, "--resume") {
			f.send(resultLine("error_during_execution", true, 0, 0, 0, 0))
			f.die()
		}
	}
	id := "22222222-3333-4444-8555-666666666666"
	h.writeReadyJournal(id, "")
	err := h.srv.ResumeThread(context.Background(), id, ports.ThreadSpec{Cwd: h.cwd})
	if err == nil || errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("refusal with the journal on disk: %v", err)
	}
}

func TestResumeQuietProcessIsResumed(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := "33333333-4444-4555-8666-777777777777"
	h.writeReadyJournal(id, "")
	if err := h.srv.ResumeThread(context.Background(), id, ports.ThreadSpec{Cwd: h.cwd}); err != nil {
		t.Fatal(err)
	}
	argv := h.runner.process(t, 0).Argv
	requirePair(t, argv, "--resume", id)
	if argsHave(argv, "--session-id") {
		t.Fatal("resumed session passed --session-id")
	}
	if err := h.srv.ResumeThread(context.Background(), id, ports.ThreadSpec{Cwd: h.cwd}); err != nil || h.runner.count() != 1 {
		t.Fatalf("second resume of a running thread: %v, processes %d", err, h.runner.count())
	}
}

// The answer of a resumed process ends the wait at once: the person does not pay the refusal window.
func TestResumeGoesOnAsSoonAsTheProcessAnswers(t *testing.T) {
	h := newHarness(t, time.Hour)
	id := "44444444-4444-4555-8666-777777777777"
	h.writeReadyJournal(id, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.srv.ResumeThread(ctx, id, ports.ThreadSpec{Cwd: h.cwd}); err != nil {
		t.Fatal(err)
	}
	h.startTurn(id, "u1", "hi")
	f := h.runner.session(t, 0)
	h.ackOpening(f, "u1")
	f.send(resultLine("success", false, 1, 0, 0, 1))
	events := untilCompleted(t, h.srv.Events())
	if last := events[len(events)-1]; last.Status != "completed" {
		t.Fatalf("the greeting changed the turn: %+v", last)
	}
}

// A deleted thread takes its process with it; the other conversations of the computer go on.
func TestDeleteThreadEndsItsProcessOnly(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	gone, stays := h.startThread(), h.startThread()
	for range 2 {
		if err := h.srv.DeleteThread(t.Context(), gone); err != nil {
			t.Fatal(err)
		}
	}
	waitValue(t, h.runner.session(t, 0).reaped)
	if h.srv.find(gone) != nil || h.srv.find(stays) == nil || h.runner.session(t, 1).killCount() != 0 {
		t.Fatal("the wrong thread went")
	}
}

// The unit of a system host serves one start: a fresh server may resume, one that already started a process may not.
func TestIsolatedServerResumesOnlyAsItsFirstStart(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	h.srv.loginBind, h.srv.journals = "claude", []string{filepath.Join(h.cfgDir, "projects")}
	id := "55555555-4444-4555-8666-777777777777"
	h.writeReadyJournal(id, "")
	// Without the write barrier the start itself is refused, which shows that the resume went as far as the start.
	if err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd}); err == nil || errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("first resume of a fresh unit: %v", err)
	}
	h.srv.spawned = true
	if err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd}); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("resume in a spent unit: %v", err)
	}
}

func TestProcessExitFailsTurnAndServerStays(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	f.die()
	evs := untilCompleted(t, h.srv.Events())
	if end := evs[len(evs)-1]; end.Status != "failed" || end.Error != "claude process exited" || end.TurnID != "u1" {
		t.Fatalf("turn of a dead process ended %+v", end)
	}
	select {
	case <-h.srv.Done():
		t.Fatal("the server ended with one of its processes")
	default:
	}
	if _, err := h.srv.SteerTurn(context.Background(), id, "u1", ports.TurnInput{ClientMessageID: "u9", Text: "late"}); !errors.Is(err, ports.ErrNoActiveTurn) {
		t.Fatalf("steer into a dead process: %v", err)
	}
	h.writeReadyJournal(id, "")
	if _, err := h.srv.StartTurn(context.Background(), id, ports.TurnInput{ClientMessageID: "u2", Text: "again"}); err != nil {
		t.Fatalf("StartTurn after the exit: %v", err)
	}
	if h.runner.count() != 2 {
		t.Fatalf("processes %d, want 2", h.runner.count())
	}
	requirePair(t, h.runner.process(t, 1).Argv, "--resume", id)
}

func TestCloseEndsEverything(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	dir := h.srv.privDir
	f := h.runner.session(t, 0)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.srv.Done():
	default:
		t.Fatal("Done is not closed after Close")
	}
	if _, err := h.srv.StartTurn(context.Background(), id, ports.TurnInput{ClientMessageID: "u2", Text: "x"}); !errors.Is(err, ports.ErrServerExited) {
		t.Fatalf("StartTurn after Close: %v", err)
	}
	if _, err := h.srv.UserMessages(context.Background(), id); !errors.Is(err, ports.ErrServerExited) {
		t.Fatalf("UserMessages after Close: %v", err)
	}
	for range 100 {
		if _, ok := <-h.srv.Events(); !ok {
			break
		}
	}
	if _, ok := <-h.srv.Events(); ok {
		t.Fatal("Events is open after Close")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("private directory survived Close: %v", err)
	}
	if f.killCount() == 0 {
		t.Fatal("the process was not killed")
	}
	select {
	case <-h.srv.listener.(*fakeListener).done:
	default:
		t.Fatal("the MCP listener was not closed")
	}
}

func TestSpecValidation(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	bad := map[string]ports.ThreadSpec{
		"name":      {DynamicTools: []ports.DynamicTool{{Name: "bad name"}}},
		"duplicate": {DynamicTools: []ports.DynamicTool{{Name: "say"}, {Name: "say"}}},
		"schema":    {DynamicTools: []ports.DynamicTool{{Name: "say", InputSchema: json.RawMessage(`{"type":"array"}`)}}},
	}
	for name, spec := range bad {
		if _, err := h.srv.StartThread(context.Background(), spec); err == nil {
			t.Fatalf("%s: spec accepted", name)
		}
	}
	if h.runner.count() != 0 {
		t.Fatalf("a refused spec started %d processes", h.runner.count())
	}
}

func TestEncodeInputImages(t *testing.T) {
	dir := t.TempDir()
	png := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(png, append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := encodeInput(ports.TurnInput{ClientMessageID: "u1", Text: "see", Images: []string{png}})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Message struct {
			Content []struct {
				Type   string `json:"type"`
				Source struct {
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
				} `json:"source"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatal(err)
	}
	data, _ := base64.StdEncoding.DecodeString(got.Message.Content[1].Source.Data)
	if got.Message.Content[1].Type != "image" || got.Message.Content[1].Source.MediaType != "image/png" || len(data) != 11 {
		t.Fatalf("image block %+v", got.Message.Content)
	}
	text := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(text, []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := encodeInput(ports.TurnInput{ClientMessageID: "u1", Images: []string{text}}); err == nil {
		t.Fatal("an unsupported image type was accepted")
	}
	huge := filepath.Join(dir, "c.bin")
	if err := os.WriteFile(huge, append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, maxImageBytes)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := encodeInput(ports.TurnInput{ClientMessageID: "u1", Images: []string{huge}}); err == nil {
		t.Fatal("an image over 5 MiB was accepted")
	}
	if _, err := encodeInput(ports.TurnInput{ClientMessageID: "u1"}); err == nil {
		t.Fatal("an empty input was accepted")
	}
}

func TestLiveSearchKeepsOnlyApprovedTools(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	_, err := h.srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: h.cwd, Config: map[string]any{"web_search": "live"}, DynamicTools: []ports.DynamicTool{{Name: "say", Description: "speak"}}})
	if err != nil {
		t.Fatal(err)
	}
	args := h.runner.process(t, 0).Argv
	requirePair(t, args, "--tools", "WebSearch")
	requirePair(t, args, "--allowedTools", "WebSearch,mcp__breans_loop__say")
}
