package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// TestEachExecutorRunsOnItsOwnBackend: a Claude manifest starts its thread on the Claude backend, a Codex one on the Codex backend,
// each with one server per executor and principal; an executor without a backend is not given (IMPL-083 phase 1b).
func TestEachExecutorRunsOnItsOwnBackend(t *testing.T) {
	codex, claude := &fakeServerLauncher{}, &fakeServerLauncher{}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	spec := func(bin string) func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
		return func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: bin}, nil, nil
		}
	}
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Launcher: codex, Server: spec("/bin/codex"),
		Backends: map[string]AssistantBackend{"claude": {Launcher: claude, Server: spec("/bin/claude-work-2")}},
		Link:     &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: t.TempDir(), Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{loops: loops, reports: reports}
	a := loopArgs("s1", "c1", 1, "d1")
	a.Manifest.Executor = "claude"
	a.Manifest = freezeManifest(a.Manifest)
	f.send(t, a)
	eventually(t, "claude delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	f.send(t, loopArgs("s2", "c2", 1, "d2"))
	eventually(t, "codex delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	if claude.last() == nil || codex.last() == nil || len(claude.servers) != 1 || len(codex.servers) != 1 {
		t.Fatalf("servers: claude %d, codex %d", len(claude.servers), len(codex.servers))
	}
	if h := claude.last().history(); len(h) < 1 || h[0] != "start_thread:prompt d1" {
		t.Fatalf("claude calls %q", h)
	}
	if h := codex.last().history(); len(h) < 1 || h[0] != "start_thread:prompt d2" {
		t.Fatalf("codex calls %q", h)
	}
	other := loopArgs("s3", "c3", 1, "d3")
	other.Manifest.Executor = "gemini"
	other.Manifest = freezeManifest(other.Manifest)
	f.send(t, other)
	time.Sleep(300 * time.Millisecond)
	if st := f.status("c3"); st == loopv1.StatusDelivered {
		t.Fatalf("an executor without a backend was given: %q", st)
	}
	loops.mu.Lock()
	n := len(loops.servers)
	loops.mu.Unlock()
	if n != 2 {
		t.Fatalf("servers by executor and principal: %d", n)
	}
}

// TestClaudeRefusedByItsLimitEndsWithTheCause: a turn the provider refused before it did anything ends undelivered with the limit and
// its reset, not with an unknown outcome that would hold the next inputs of the pair (IMPL-116).
func TestClaudeRefusedByItsLimitEndsWithTheCause(t *testing.T) {
	claude, reports := &fakeServerLauncher{}, &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Backends: map[string]AssistantBackend{"claude": {Launcher: claude, Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/claude"}, nil, nil
		}}},
		Link: &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: t.TempDir(), Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{loops: loops, reports: reports}
	a := loopArgs("s1", "c1", 1, "d1")
	a.Manifest.Executor = "claude"
	a.Manifest = freezeManifest(a.Manifest)
	f.send(t, a)
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := claude.last()
	srv.mu.Lock()
	turn := srv.active["thread-1"]
	delete(srv.active, "thread-1")
	srv.mu.Unlock()
	reset := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	srv.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: "thread-1", TurnID: turn, Status: "failed", ErrorKind: ports.ErrorKindRateLimit, LimitUntil: reset}
	eventually(t, "undelivered", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
	if got := reports.last("c1").Reason; got != "provider_limit:2030-01-02T03:00:00Z" {
		t.Fatalf("reason %q", got)
	}
}

// TestAnotherExecutorWithTheSameDigestStartsANewThread: a manifest that moves the session to another executor never resumes the
// old thread on the new backend, even with the same digest (review F1B-09).
func TestAnotherExecutorWithTheSameDigestStartsANewThread(t *testing.T) {
	codex, claude := &fakeServerLauncher{}, &fakeServerLauncher{}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	spec := func(bin string) func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
		return func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: bin}, nil, nil
		}
	}
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Launcher: codex, Server: spec("/bin/codex"),
		Backends: map[string]AssistantBackend{"claude": {Launcher: claude, Server: spec("/bin/claude")}},
		Link:     &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: t.TempDir(), Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{loops: loops, reports: reports}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "codex delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	codex.last().finish("thread-1", "")
	eventually(t, "codex done", func() bool { return f.status("c1") == loopv1.StatusDone })
	moved := loopArgs("s1", "c2", 2, "d1")
	moved.Manifest.Executor = "claude"
	moved.Manifest = freezeManifest(moved.Manifest)
	f.send(t, moved)
	eventually(t, "claude delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	h := claude.last().history()
	if len(h) < 1 || !strings.HasPrefix(h[0], "start_thread:") {
		t.Fatalf("the claude backend did not start its own thread: %q", h)
	}
	for _, call := range h {
		if strings.HasPrefix(call, "resume:") {
			t.Fatalf("the codex thread was resumed on claude: %q", h)
		}
	}
}

// countingLauncher counts launches and lets them overlap for a while.
type countingLauncher struct {
	fakeServerLauncher
	mu       sync.Mutex
	launches int
}

func (c *countingLauncher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	c.mu.Lock()
	c.launches++
	c.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	return c.fakeServerLauncher.Launch(ctx, spec)
}

// TestOneLaunchPerExecutorAndPrincipal: sessions of one principal that need the same executor at once share one launch; no second
// server is started and released beside it (review F1B-08).
func TestOneLaunchPerExecutorAndPrincipal(t *testing.T) {
	launcher := &countingLauncher{}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Launcher: launcher, Link: &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: t.TempDir(),
		Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/codex"}, nil, nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{loops: loops, reports: reports}
	for i, s := range []string{"s1", "s2", "s3"} {
		f.send(t, loopArgs(s, "c"+s, 1, "d"+strconv.Itoa(i)))
	}
	for _, s := range []string{"s1", "s2", "s3"} {
		eventually(t, s+" delivered", func() bool { return f.status("c"+s) == loopv1.StatusDelivered })
	}
	launcher.mu.Lock()
	n := launcher.launches
	launcher.mu.Unlock()
	if n != 1 {
		t.Fatalf("launches = %d, want 1", n)
	}
}

// TestALostTurnNeverGivesItsInputAgainAndTheNextOpensANewThread: a turn whose process ended before it showed what it took ("lost", Claude)
// never gives its input again, the thread is forgotten, and the next input opens a new one, whether the thread kept no history (review
// F1B-04, round 4) or its history lacks the input. A turn that called no tool of the host did nothing: its input ends undelivered with the
// cause, so the person can repeat it at once (IMPL-129). After a call the outcome is unknown.
func TestALostTurnNeverGivesItsInputAgainAndTheNextOpensANewThread(t *testing.T) {
	for name, forget := range map[string]func(*fakeAgentServer){
		"the thread lacks the input": func(srv *fakeAgentServer) { srv.messages["thread-1"] = nil },
		"the thread kept no history": func(srv *fakeAgentServer) { srv.historyErr = ports.ErrThreadNotFound },
		"the thread shows the input": func(*fakeAgentServer) {},
		"the history cannot be read": func(srv *fakeAgentServer) { srv.historyErr = errors.New("transient") },
	} {
		for _, called := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, called %t", name, called), func(t *testing.T) {
				f := newLoopFixture(t, "", 0, nil)
				f.send(t, loopArgs("s1", "c1", 1, "d1"))
				eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
				srv := f.launcher.last()
				srv.mu.Lock()
				turn := srv.active["thread-1"]
				forget(srv)
				srv.mu.Unlock()
				status, reason := loopv1.StatusUndelivered, loopv1.UndeliveredCLICrashed
				if called {
					status, reason = loopv1.StatusOutcomeUnknown, "turn_lost"
					f.loops.toolCall(t.Context(), ports.ToolCall{ThreadID: "thread-1", TurnID: turn, CallID: "call-1", Tool: loopv1.ToolRichCheck, Arguments: json.RawMessage(`{"markdown":"x"}`)})
				}
				srv.events <- ports.AgentEvent{Kind: ports.AgentTokenUsage, ThreadID: "thread-1", Usage: &ports.AgentUsage{InputTokens: 100, OutputTokens: 10}}
				srv.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: "thread-1", TurnID: turn, Status: "lost"}
				eventually(t, status, func() bool { return f.status("c1") == status })
				r := f.reports.last("c1")
				if r.Reason != reason {
					t.Fatalf("reason = %q, want %q", r.Reason, reason)
				}
				// What the provider counted before the end is paid for, so it is reported with the input that did nothing.
				if !called && (r.Usage == nil || r.Usage.InputTokens != 100 || r.Usage.OutputTokens != 10) {
					t.Fatalf("usage of the ended turn = %+v", r.Usage)
				}
				if n := startTurns(srv); n != 1 {
					t.Fatalf("a lost turn gave its input again: %d turns", n)
				}
				f.send(t, loopArgs("s1", "c2", 2, "d1"))
				eventually(t, "a new thread", func() bool {
					n := 0
					for _, c := range srv.history() {
						if strings.HasPrefix(c, "start_thread:") {
							n++
						}
					}
					return n == 2
				})
			})
		}
	}
}

// TestAFailedTurnThatDidNothingEndsWithItsCause (IMPL-129): a turn that failed before it called a tool or wrote a word ends its input undelivered
// with the cause, so the person repeats it at once and the next message is not held. A program that ended under the turn also loses its thread.
// After a call the outcome is unknown.
func TestAFailedTurnThatDidNothingEndsWithItsCause(t *testing.T) {
	for name, tc := range map[string]struct {
		kind           ports.ErrorKind
		called         bool
		status, reason string
		threads        int
	}{
		"the program ended":           {kind: ports.ErrorKindProgramEnded, status: loopv1.StatusUndelivered, reason: loopv1.UndeliveredCLICrashed, threads: 2},
		"the provider failed":         {status: loopv1.StatusUndelivered, reason: loopv1.UndeliveredTurnFailed, threads: 1},
		"the program ended afterward": {kind: ports.ErrorKindProgramEnded, called: true, status: loopv1.StatusOutcomeUnknown, reason: "turn_failed", threads: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLoopFixture(t, "", 0, nil)
			f.send(t, loopArgs("s1", "c1", 1, "d1"))
			eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
			srv := f.launcher.last()
			srv.mu.Lock()
			turn := srv.active["thread-1"]
			srv.mu.Unlock()
			if tc.called {
				f.loops.toolCall(t.Context(), ports.ToolCall{ThreadID: "thread-1", TurnID: turn, CallID: "call-1", Tool: loopv1.ToolRichCheck, Arguments: json.RawMessage(`{"markdown":"x"}`)})
			}
			srv.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: "thread-1", TurnID: turn, Status: "failed", Error: "ended", ErrorKind: tc.kind}
			eventually(t, tc.status, func() bool { return f.status("c1") == tc.status })
			if r := f.reports.last("c1"); r.Reason != tc.reason {
				t.Fatalf("reason = %q, want %q", r.Reason, tc.reason)
			}
			f.send(t, loopArgs("s1", "c2", 2, "d1"))
			eventually(t, "the next message runs", func() bool { return f.status("c2") == loopv1.StatusDelivered })
			threads := 0
			for _, c := range srv.history() {
				if strings.HasPrefix(c, "start_thread:") {
					threads++
				}
			}
			if threads != tc.threads {
				t.Fatalf("%d threads, want %d", threads, tc.threads)
			}
		})
	}
}

// TestAMissingThreadGivesTheInputToANewOne (IMPL-129): the program says that it has no such conversation (its history was removed, or a refused
// first turn never wrote one), so the same message opens a new thread and is answered instead of ending with an unknown outcome. Claude is asked
// before the message is written, the Codex server answers the written request with a refusal.
func TestAMissingThreadGivesTheInputToANewOne(t *testing.T) {
	for name, written := range map[string]bool{"before the write": false, "as the answer to the write": true} {
		t.Run(name, func(t *testing.T) { testMissingThread(t, written) })
	}
}

func testMissingThread(t *testing.T, written bool) {
	t.Helper()
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	eventually(t, "delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	srv.mu.Lock()
	srv.events <- ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: "thread-1", TurnID: srv.active["thread-1"], Status: "completed"}
	srv.missing, srv.missingAnswers = "thread-1", written
	srv.mu.Unlock()
	eventually(t, "done", func() bool { return f.status("c1") == loopv1.StatusDone })
	f.send(t, loopArgs("s1", "c2", 2, "d1"))
	eventually(t, "c2 delivered", func() bool { return f.status("c2") == loopv1.StatusDelivered })
	srv = f.launcher.last()
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.messages["thread-2"]) != 1 || srv.messages["thread-2"][0].ClientMessageID != "c2" {
		t.Fatalf("messages by thread: %v", srv.messages)
	}
}

// TestStatusLinesPastTheBoundBecomeOneLine: when even the status lines of the files do not fit the signed input bound, the input
// names how many files were left out in one line (review round 4, F1B-23).
func TestStatusLinesPastTheBoundBecomeOneLine(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	files := make([]loopv1.Attachment, 8)
	for i := range files {
		files[i] = loopv1.Attachment{MediaID: "m" + strconv.Itoa(i), MessageID: "msg", Name: strings.Repeat("x", 60) + ".png", Kind: "image", Status: "unreadable", Reason: "битый файл"}
	}
	images, _, text, dir := f.loops.prepareLoopAttachments(context.Background(), "s1", files, 200)
	if len(images) != 0 || dir != "" || !strings.Contains(text, "Вложений не передано: 8") || int64(len(text))+2 > 200 {
		t.Fatalf("images %v dir %q text %q (%d bytes)", images, dir, text, len(text))
	}
	// A bound smaller than the line itself gets nothing about the files.
	if images, _, text, _ := f.loops.prepareLoopAttachments(context.Background(), "s1", files, 40); len(images) != 0 || text != "" {
		t.Fatalf("a 40-byte bound got %q", text)
	}
}

// TestAnInputPastItsSignedBoundIsNotSent: an input whose text with the opening prompt of its thread is past the signed input bound never
// reaches the CLI; it is reported undelivered, and the next input of the same thread is still charged with the prompt until one was sent
// (review rounds 6 and 7, F1B-23).
func TestAnInputPastItsSignedBoundIsNotSent(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	prompt := strings.Repeat("p", 1000)
	in := func(id string, seq, bound int64) loopv1.InputArgs {
		a := loopArgs("s1", id, seq, "d1")
		a.Manifest.SystemPrompt, a.MaxInputBytes = prompt, bound
		a.Manifest = freezeManifest(a.Manifest)
		return a
	}
	f.send(t, in("c1", 1, 100))
	eventually(t, "c1 undelivered", func() bool { return f.status("c1") == loopv1.StatusUndelivered })
	if r := f.reports.last("c1"); r.Reason != loopInputTooLarge {
		t.Fatalf("reason %q", r.Reason)
	}
	// 500 bytes hold the text of c2 but not the text with the 1000-byte opening prompt: the thread has had no input yet.
	f.send(t, in("c2", 2, 500))
	eventually(t, "c2 undelivered", func() bool { return f.status("c2") == loopv1.StatusUndelivered })
	for _, c := range f.launcher.last().history() {
		if strings.HasPrefix(c, "start_turn:") {
			t.Fatalf("an input past its bound was sent: %q", c)
		}
	}
	f.send(t, in("c3", 3, 4096))
	eventually(t, "c3 delivered", func() bool { return f.status("c3") == loopv1.StatusDelivered })
}

type refusedClaudeStart struct{ guardedServer }

func (refusedClaudeStart) StartThread(context.Context, ports.ThreadSpec) (string, error) {
	return "", ports.ErrNotStarted
}

type exitedClaude struct{ guardedServer }

func (s exitedClaude) StartTurn(ctx context.Context, thread string, in ports.TurnInput) (string, error) {
	if s.turnCount() > 0 {
		return "", ports.ErrNotStarted
	}
	return s.guardedServer.StartTurn(ctx, thread, in)
}

type rotatingLauncher struct{ fakeServerLauncher }

func (l *rotatingLauncher) Launch(ctx context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	first := l.last() == nil
	srv, err := l.fakeServerLauncher.Launch(ctx, spec)
	if first {
		return refusedClaudeStart{srv.(guardedServer)}, err
	}
	if len(l.servers) == 2 {
		return exitedClaude{srv.(guardedServer)}, err
	}
	return srv, err
}

type loginRevision struct {
	mu    sync.Mutex
	value string
}

func (v *loginRevision) Version(context.Context, string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.value, nil
}

// A failed dispatch burns its unit ID. The retry needs a new attempt, and
// activating a new login must retire the next server before the next turn.
func TestSystemClaudeRebuildsAfterRefusalAndRotation(t *testing.T) {
	launcher := &rotatingLauncher{}
	versions := &loginRevision{value: "a"}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	backend := AssistantBackend{Versions: versions, Launcher: launcher, SessionServer: func(context.Context, string, string) (ports.AgentServerSpec, func() error, error) {
		return ports.AgentServerSpec{Bin: "/bin/claude"}, nil, nil
	}}
	loops := NewAssistantLoops(AssistantLoopsConfig{ServerPerSession: true, System: true, Backends: map[string]AssistantBackend{"claude": backend}, Link: &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{loops: loops, reports: reports}
	for i, cmd := range []string{"c1", "c2", "c3"} {
		a := loopArgs("s1", cmd, int64(i+1), "d1")
		a.Manifest.Executor = "claude"
		a.Manifest = freezeManifest(a.Manifest)
		f.send(t, a)
		eventually(t, "delivered after retry", func() bool { return f.status(cmd) == loopv1.StatusDelivered })
		launcher.last().finish("thread-1", "")
		eventually(t, "turn finished", func() bool { return f.status(cmd) == loopv1.StatusDone })
		versions.mu.Lock()
		if i == 1 {
			versions.value = "b"
		}
		versions.mu.Unlock()
	}
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	if len(launcher.servers) != 4 {
		t.Fatalf("launch count %d", len(launcher.servers))
	}
}

func TestLiveSearchRequiresNewChatManifest(t *testing.T) {
	loops := &AssistantLoops{}
	// An Assignment profile carries search when Messenger set it, which it does only for the agent's own initiative (D-223 item 7).
	for _, profile := range []string{loopv1.ToolProfileText, loopv1.ToolProfileComputer, loopv1.ToolProfileGroupText, loopv1.ToolProfileAssignmentText, loopv1.ToolProfileAssignmentComputer, ""} {
		for _, enabled := range []bool{false, true} {
			m := loopv1.Manifest{ToolProfile: profile, Catalog: "product-read-v1", WebSearch: enabled}
			spec := loops.threadSpec("/private", m)
			want := "disabled"
			if enabled && profile != "" {
				want = "live"
			}
			if spec.Config["web_search"] != want || spec.Sandbox != "read-only" || spec.ApprovalPolicy != "never" {
				t.Fatalf("profile %q enabled %t: %+v", profile, enabled, spec)
			}
		}
	}
}
