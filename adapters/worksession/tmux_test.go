package worksession_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// TestMain lets tmux run this test binary as the fake interactive agent.
func TestMain(m *testing.M) {
	if code, ok := worksession.Subcommand(os.Args); ok {
		os.Exit(code)
	}
	if len(os.Args) == 3 && os.Args[1] == "spawn-setsid" {
		// A program that starts a descendant in a new session (setsid), as a
		// CLI tool or daemon might, then waits for input.
		child := exec.Command("sleep", "300")
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		_ = os.WriteFile(os.Args[2], []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newTmux(t *testing.T) *worksession.Tmux {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwt")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir, Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + dir}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		live, _ := tm.List(context.Background())
		for _, l := range live {
			_ = tm.Stop(context.Background(), l.Key)
		}
		_ = os.RemoveAll(dir)
	})
	return tm
}

// screen collects what one attachment renders.
type screen struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *screen) collect(r io.Reader) {
	chunk := make([]byte, 4096)
	for {
		n, err := r.Read(chunk)
		s.mu.Lock()
		s.buf.Write(chunk[:n])
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (s *screen) wait(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		ok := strings.Contains(s.buf.String(), want)
		s.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("screen never showed %q", want)
}

func start(t *testing.T, tm *worksession.Tmux, key, task string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := worksession.Launcher{Fake: true, Self: self}.Launch(ws1.StartArgs{Key: key, AgentName: "Ada", Task: task}, "/tmp", "/home", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.Start(context.Background(), ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: launch.Argv, Input: launch.Input, Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	// The task waits for the agent's prompt and is then typed once.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		r, err := tm.Readiness(context.Background(), key)
		if err == nil && r == ports.InputReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake agent never showed its prompt")
		}
	}
	if err := tm.Deliver(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	if pending, _ := tm.Pending(context.Background()); len(pending) != 0 {
		t.Fatalf("a delivered task is still pending: %v", pending)
	}
}

func waitAwaiting(t *testing.T, tm *worksession.Tmux, key string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		live, err := tm.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range live {
			if l.Key == key && l.AwaitingInput {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("session %s never confirmed waiting for input", key)
}

func TestBarePromptReadsDetachedTmuxComposer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, key, prompt string
		bare              bool
	}{
		{"generated placeholder", "aabb000000000033", "\x1b[2mAsk Codex to do anything\x1b[0m", true},
		{"same words typed by user", "aabb000000000034", "Ask Codex to do anything", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tm := newTmux(t)
			screen := "\x1b[2J\x1b[H› " + tt.prompt + "\r\n\r\n  Default mode · ? for shortcuts\x1b[1;3H"
			err := tm.Start(t.Context(), ports.WorkSessionSpec{
				Key: tt.key, Dir: "/tmp", Cols: 100, Rows: 30,
				Argv: []string{"/bin/sh", "-c", `printf '%s' "$1"; exec sleep 30`, "composer-fixture", screen},
			})
			if err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				ready, err := tm.Readiness(t.Context(), tt.key)
				if err == nil && ready == ports.InputReady {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("synthetic composer did not reach ordinary readiness")
				}
			}
			bare, err := tm.BarePrompt(t.Context(), tt.key, "codex")
			if err != nil || bare != tt.bare {
				t.Fatalf("empty composer = %v, want %v; error: %v", bare, tt.bare, err)
			}
		})
	}
}

// TestTmuxSessionSurvivesDetachAndStopsWholeGroup covers MT-A01/A03 on the
// host: the same key is never started twice, a detached client leaves the
// process running, a new client sees the earlier screen, Ctrl+C reaches the
// program and stop ends the session and its process.
func TestTmuxSessionSurvivesDetachAndStopsWholeGroup(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	key := "a1b2c3d4e5f6a7b8"
	// A unique task so no other process on this machine can contain it.
	task := "check the tests " + strconv.FormatInt(time.Now().UnixNano(), 36)
	start(t, tm, key, task)
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: []string{"/bin/echo", "x"}, Cols: 80, Rows: 24}); !errors.Is(err, ports.ErrWorkSessionExists) {
		t.Fatalf("second start of one key = %v, want ErrExists", err)
	}
	waitAwaiting(t, tm, key)
	if ps, _ := exec.Command("ps", "-axww", "-o", "args").Output(); bytes.Contains(ps, []byte(task)) {
		t.Fatal("the task is visible in the process list")
	}

	writer, err := tm.Attach(ctx, key, false, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	var first screen
	go first.collect(writer)
	first.wait(t, task)
	if _, err := writer.Write([]byte("first instruction\r")); err != nil {
		t.Fatal(err)
	}
	first.wait(t, `received "first instruction"`)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	live, err := tm.List(ctx)
	if err != nil || len(live) != 1 || !live[0].Alive {
		t.Fatalf("after detach live = %+v, %v; want the running session", live, err)
	}
	replay, err := tm.Capture(ctx, key)
	if err != nil || !bytes.Contains(replay, []byte(`received "first instruction"`)) {
		t.Fatalf("replay misses the earlier screen: %v", err)
	}

	viewer, err := tm.Attach(ctx, key, true, 60, 20)
	if err != nil {
		t.Fatal(err)
	}
	var second screen
	go second.collect(viewer)
	second.wait(t, "first instruction")
	// A viewing client's keys never reach the program.
	if _, err := viewer.Write([]byte("from viewer\r")); !errors.Is(err, worksession.ErrReadOnly) {
		t.Fatalf("viewer write = %v, want ErrReadOnly", err)
	}
	if err := tm.Interrupt(ctx, key); err != nil {
		t.Fatal(err)
	}
	second.wait(t, "^C")
	time.Sleep(300 * time.Millisecond)
	if out, _ := tm.Capture(ctx, key); bytes.Contains(out, []byte("from viewer")) {
		t.Fatal("a read-only client wrote into the session")
	}
	_ = viewer.Close()

	if err := tm.Stop(ctx, key); err != nil {
		t.Fatal(err)
	}
	if live, _ := tm.List(ctx); len(live) != 0 {
		t.Fatalf("after stop live = %+v", live)
	}
	if err := tm.Stop(ctx, key); err != nil {
		t.Fatalf("repeated stop = %v, want nil", err)
	}
	if _, err := tm.Attach(ctx, key, true, 80, 24); !errors.Is(err, ports.ErrWorkSessionMissing) {
		t.Fatalf("attach after stop = %v, want ErrMissing", err)
	}
}

func TestTmuxRefusesShellAndForeignKeys(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: "a1b2c3d4e5f6a7b9", Dir: "/tmp", Argv: []string{"/bin/sh"}, Cols: 80, Rows: 24}); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("single-argument command = %v, want ErrInvalid (tmux would use a shell)", err)
	}
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: "../etc", Dir: "/tmp", Argv: []string{"/bin/echo", "x"}, Cols: 80, Rows: 24}); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("foreign key = %v, want ErrInvalid", err)
	}
	if _, err := (worksession.Launcher{Real: false}).Launch(ws1.StartArgs{Key: "a1b2c3d4e5f6a7b9", Executor: "codex", Task: "x"}, "/tmp", "/home", ""); !errors.Is(err, worksession.ErrUnverified) {
		t.Fatalf("unverified real executor = %v", err)
	}
}

// isolationProbe records the isolation calls and wraps argv in env(1).
type isolationProbe struct {
	mu       sync.Mutex
	prepared []string
	stopped  []string
	// calls is the order of the isolation calls: prepare, install (with its principal and settings), wrap.
	calls []string
	// installErr is returned by InstallProfileSettings (IMPL-059 B8d2a).
	installErr error
	// failStop is returned by Stop (an unproven unit).
	failStop error
	// stopFn, when set, answers Stop instead (a simulated launcher).
	stopFn func(key string) error
}

func (p *isolationProbe) Prepare(dir string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prepared = append(p.prepared, dir)
	p.calls = append(p.calls, "prepare")
	return nil
}

func (p *isolationProbe) Wrap(_ string, proc ports.Process, _ []string) (argv, env []string, err error) {
	p.mu.Lock()
	p.calls = append(p.calls, "wrap")
	p.mu.Unlock()
	return append([]string{"/usr/bin/env"}, proc.Argv...), proc.Env, nil
}

// InstallProfileSettings records the install with its principal, settings and MCP file (IMPL-059 B8d2a, B8d2c).
func (p *isolationProbe) InstallProfileSettings(_ context.Context, _, principal string, settings, mcp []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	call := "install " + principal + " " + string(settings)
	if len(mcp) > 0 {
		call += " mcp " + string(mcp)
	}
	p.calls = append(p.calls, call)
	return p.installErr
}

// TestStartInstallsProfileSettingsBetweenPrepareAndWrap: a worker profile's settings are installed after the work folder is
// shared and before the CLI's unit is wrapped, for the spec's principal (IMPL-059 B8d2a). A failed install stops the start
// before any unit is wrapped, and settings without isolation are refused.
// TestStartInstallsCodexProfileRecordBeforeWrap: a Codex profile start records its profile session through the root before the
// isolation wraps the process, as a Claude profile start does (IMPL-059 B8 audit Assignment).
func TestStartInstallsCodexProfileRecordBeforeWrap(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwpc")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck // test cleanup
	ctx := context.Background()
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
	s := ports.WorkSessionSpec{Key: "a1b2c3d4e5f6a7b8", Dir: dir, Argv: []string{"/bin/sleep", "30"}, Cols: 80, Rows: 24}
	s.Principal, s.ProfileSettings = "viena-codex", []byte(`{"codex_profile":true}`)
	probe := &isolationProbe{}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux", Env: env, Isolation: probe})
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.Start(ctx, s); err != nil {
		t.Fatal(err)
	}
	defer tm.Stop(ctx, s.Key) //nolint:errcheck // test cleanup
	if want := []string{"prepare", `install viena-codex {"codex_profile":true}`, "wrap"}; !slices.Equal(probe.calls, want) {
		t.Fatalf("isolation calls = %q, want %q", probe.calls, want)
	}
}

func TestStartInstallsProfileSettingsBetweenPrepareAndWrap(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwps")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck // test cleanup
	ctx := context.Background()
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
	spec := func(key string) ports.WorkSessionSpec {
		s := ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "30"}, Cols: 80, Rows: 24}
		s.Principal, s.ProfileSettings = "viena-claude", []byte(`{"theme":"dark"}`)
		return s
	}
	probe := &isolationProbe{}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux", Env: env, Isolation: probe})
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.Start(ctx, spec("d1e2f3a4b5c6d7e8")); err != nil {
		t.Fatal(err)
	}
	defer tm.Stop(ctx, "d1e2f3a4b5c6d7e8") //nolint:errcheck // test cleanup
	if want := []string{"prepare", `install viena-claude {"theme":"dark"}`, "wrap"}; !slices.Equal(probe.calls, want) {
		t.Fatalf("isolation calls = %q, want %q", probe.calls, want)
	}
	// The MCP file travels with the settings in the same install (IMPL-059 B8d2c) and never without them.
	withMCP := &isolationProbe{}
	tm, err = worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux4", Env: env, Isolation: withMCP})
	if err != nil {
		t.Fatal(err)
	}
	mcpSpec := spec("c1d2e3f4a5b6c7d8")
	mcpSpec.ProfileMCP = []byte(`{"mcpServers":{}}`)
	if err := tm.Start(ctx, mcpSpec); err != nil {
		t.Fatal(err)
	}
	defer tm.Stop(ctx, "c1d2e3f4a5b6c7d8") //nolint:errcheck // test cleanup
	if want := []string{"prepare", `install viena-claude {"theme":"dark"} mcp {"mcpServers":{}}`, "wrap"}; !slices.Equal(withMCP.calls, want) {
		t.Fatalf("isolation calls with MCP = %q, want %q", withMCP.calls, want)
	}
	orphan := spec("b1c2d3e4f5a6b7c8")
	orphan.ProfileSettings, orphan.ProfileMCP = nil, []byte(`{"mcpServers":{}}`)
	if err := tm.Start(ctx, orphan); err == nil {
		t.Fatal("an MCP file without settings must be refused")
	}

	failing := &isolationProbe{installErr: errors.New("synthetic install refusal")}
	tm, err = worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux2", Env: env, Isolation: failing})
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.Start(ctx, spec("e1f2a3b4c5d6e7f8")); err == nil {
		t.Fatal("a failed install must stop the start")
	}
	if want := []string{"prepare", `install viena-claude {"theme":"dark"}`}; !slices.Equal(failing.calls, want) {
		t.Fatalf("after a failed install the calls were %q, want %q", failing.calls, want)
	}

	bare, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux3", Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if err := bare.Start(ctx, spec("f1a2b3c4d5e6f7a8")); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("settings without isolation = %v, want ErrInvalid", err)
	}
}

func (p *isolationProbe) Stop(key string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = append(p.stopped, key)
	if p.stopFn != nil {
		return p.stopFn(key)
	}
	return p.failStop
}

// TestStopKillsSetsidDescendantsAndTheIsolationUnit covers MT-T07/T10 on
// this platform: a descendant that left the pane's process group with
// setsid does not survive Stop, and an isolated session's unit is stopped.
// The Linux cgroup kill itself (agentlauncher, systemd user scope) is not
// exercised here.
func TestStopKillsSetsidDescendantsAndTheIsolationUnit(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwi")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck // test cleanup
	probe := &isolationProbe{}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux", Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}, Isolation: probe})
	if err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	key, pidFile := "c1b2c3d4e5f6a7b8", dir+"/child.pid"
	ctx := context.Background()
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{self, "spawn-setsid", pidFile}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	var child int
	for deadline := time.Now().Add(5 * time.Second); child == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the setsid child never started")
		}
		raw, _ := os.ReadFile(pidFile)
		child, _ = strconv.Atoi(string(raw))
	}
	if syscall.Kill(child, 0) != nil {
		t.Fatal("the setsid child is not running")
	}
	if err := tm.Stop(ctx, key); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if syscall.Kill(child, 0) == nil {
		_ = syscall.Kill(child, syscall.SIGKILL)
		t.Fatal("a setsid descendant survived Stop")
	}
	probe.mu.Lock()
	defer probe.mu.Unlock()
	if len(probe.prepared) != 1 || probe.prepared[0] != dir || len(probe.stopped) != 1 || probe.stopped[0] != key {
		t.Fatalf("isolation calls: prepared=%v stopped=%v", probe.prepared, probe.stopped)
	}
}

// TestRealSessionsNeedIsolationOrTheOwnersMachine covers 09 §8: a real
// provider CLI never runs as the host worker's user on a shared host; a
// personal machine on Linux gets its own systemd user scope.
func TestRealSessionsNeedIsolationOrTheOwnersMachine(t *testing.T) {
	t.Parallel()
	args := ws1.StartArgs{Key: "d1b2c3d4e5f6a7b8", Executor: "codex", Task: "x"}
	shared := worksession.Launcher{Real: true, Codex: "/usr/bin/codex"}
	if _, err := shared.Launch(args, "/tmp", "/home", ""); !errors.Is(err, ports.ErrIsolationRequired) {
		t.Fatalf("shared host without isolation = %v", err)
	}
	for _, ok := range []worksession.Launcher{{Real: true, Codex: "/usr/bin/codex", Isolated: true}, {Real: true, Codex: "/usr/bin/codex", Personal: true, Self: "/usr/bin/hostworker"}} {
		if l, err := ok.Launch(args, "/tmp", "/home", ""); err != nil || slices.Contains(l.Argv, "x") {
			t.Fatalf("launch = %+v, %v; the task must not be in argv", l, err)
		}
	}
	want := []string{"/usr/bin/systemd-run", "--user", "--scope", "--quiet", "--unit", "breans-ws-" + args.Key, "--", "/bin/prog", "a"}
	if got := worksession.ScopeArgv(args.Key, []string{"/bin/prog", "a"}); !slices.Equal(got, want) {
		t.Fatalf("scope argv = %v", got)
	}
}

// hasWindowSize reports whether the installed tmux has window-size and
// resize-window (2.9 and newer).
func hasWindowSize(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("tmux", "-V").Output()
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(\d+)\.(\d+)`).FindStringSubmatch(string(out))
	if m == nil {
		return true
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 2 || major == 2 && minor >= 9
}

// TestTmuxWindowSizeStaysWithTheWriter: a larger viewer never resizes the
// window, and the server configuration carries no global window-size — tmux
// 3.3a (Debian 12) crashes the server on a global "window-size manual", so
// Start sets the option per window instead.
func TestTmuxWindowSizeStaysWithTheWriter(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwt")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir, Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + dir}})
	if err != nil {
		t.Fatal(err)
	}
	key := "c1d2e3f4a5b6c7d8"
	t.Cleanup(func() {
		_ = tm.Stop(context.Background(), key)
		_ = os.RemoveAll(dir)
	})
	conf, err := os.ReadFile(dir + "/tmux.conf")
	if err != nil || bytes.Contains(conf, []byte("window-size")) {
		t.Fatalf("server configuration must not set window-size: %v", err)
	}
	start(t, tm, key, "size check")
	if !hasWindowSize(t) {
		// tmux 2.8 has no per-window size: the window follows the smallest
		// client, so only the no-op of ResizeWindow is checked.
		if err := tm.ResizeWindow(context.Background(), key, 90, 25); err != nil {
			t.Fatalf("resize on tmux without resize-window = %v, want a no-op", err)
		}
		t.Log("tmux before 2.9: the writer's window is not protected from a smaller viewer")
		return
	}
	viewer, err := tm.Attach(context.Background(), key, true, 200, 60)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close() //nolint:errcheck // test cleanup
	var seen screen
	go seen.collect(viewer)
	seen.wait(t, "size check")
	size := func() string {
		out, err := exec.Command("tmux", "-S", worksession.SocketOf(tm, key), "display-message", "-p", "-t", "=bw-"+key+":", "#{window_width}x#{window_height}").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := size(); got != "100x30" {
		t.Fatalf("window size with a larger viewer = %s, want the writer's 100x30", got)
	}
	if err := tm.ResizeWindow(context.Background(), key, 90, 25); err != nil {
		t.Fatal(err)
	}
	if got := size(); got != "90x25" {
		t.Fatalf("window size after the writer's resize = %s, want 90x25", got)
	}
}

// TestReadinessPatternsOfRealCLIScreens pins prompt shapes captured from the
// real CLIs: Claude's framed "❯" line with a no-break space is ready, and
// Codex's passive update banner does not hide its supported input prompt.
func TestReadinessPatternsOfRealCLIScreens(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("─", 40)
	ready := rule + "\n❯ Try \"fix lint errors\"\n" + rule + "\n"
	trust := " Quick safety check: Is this a project you created or one you trust?\n ❯ No, exit\n   Yes, I trust this folder\n Enter to confirm · Esc to cancel\n"
	codex := "› Ask Codex to do anything\n  GPT medium · /tmp/x\n  ? for shortcuts\n"
	passiveUpdate := "╭───────────────────────────────────────────────────────────────╮\n" +
		"│ ✨ Update available! 0.161.0 -> 0.162.0                       │\n" +
		"│ See https://github.com/openai/codex for installation options. │\n" +
		"╰───────────────────────────────────────────────────────────────╯\n"
	for _, tc := range []struct {
		name   string
		screen string
		want   ports.InputReadiness
	}{
		{"claude framed prompt", ready, ports.InputReady},
		{"claude trust question", trust, ports.InputQuestion},
		{"codex prompt", codex, ports.InputReady},
		{"passive update banner with idle prompt", passiveUpdate + codex, ports.InputReady},
		{"passive update banner with busy prompt", passiveUpdate + codex + "  esc to interrupt\n", ports.InputBusy},
		{"update picker despite stale ready prompt", "Update now (runs `codex update`)\nSkip until next version\n" + codex, ports.InputQuestion},
		{"trust question despite ready prompt", trust + codex, ports.InputQuestion},
		{"enter confirmation despite ready prompt", "Press Enter to continue\n" + codex, ports.InputQuestion},
		{"yes no question despite ready prompt", "Continue? (y/n)\n" + codex, ports.InputQuestion},
		{"passive banner without supported prompt", passiveUpdate, ports.InputQuestion},
		{"loading", "loading…\n", ports.InputStarting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := worksession.ScreenReadiness(tc.screen); got != tc.want {
				t.Fatalf("readiness of %s = %d, want %d", tc.name, got, tc.want)
			}
		})
	}
}

// TestStopReportsAnUnprovenIsolationUnit: when the isolation cannot prove its
// unit stopped, Stop fails (the host keeps the credential lease) even though
// the tmux session is already gone; a later Stop can retry.
func TestStopReportsAnUnprovenIsolationUnit(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwu")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck // test cleanup
	broken := errors.New("completion unknown")
	probe := &isolationProbe{failStop: broken}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux", Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}, Isolation: probe})
	if err != nil {
		t.Fatal(err)
	}
	key, ctx := "e1b2c3d4e5f6a7b8", context.Background()
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	if err := tm.Stop(ctx, key); !errors.Is(err, broken) {
		t.Fatalf("Stop with an unproven unit = %v, want the isolation error", err)
	}
	if err := tm.Stop(ctx, key); !errors.Is(err, broken) {
		t.Fatalf("retry on a missing session = %v, want the isolation error again", err)
	}
	probe.mu.Lock()
	probe.failStop = nil
	probe.mu.Unlock()
	if err := tm.Stop(ctx, key); err != nil {
		t.Fatalf("retry after the proof = %v", err)
	}
}

// TestTmuxEmptyTaskOpensAndTakeoverKeepsTheHistory: a session opened without a
// start task has nothing pending, shows the agent's prompt and takes the
// first typed line; when another client takes the writer's place it resizes
// the window, types, and the replay of a later attach holds both writers' lines.
func TestTmuxEmptyTaskOpensAndTakeoverKeepsTheHistory(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	key := "f1b2c3d4e5f6a7b8"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := worksession.Launcher{Fake: true, Self: self}.Launch(ws1.StartArgs{Key: key, AgentName: "Ada"}, "/tmp", "/home", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(launch.Input) != 0 {
		t.Fatalf("an empty task produced input %q", launch.Input)
	}
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: launch.Argv, Input: launch.Input, Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	if pending, _ := tm.Pending(ctx); len(pending) != 0 {
		t.Fatalf("an empty task is pending: %v", pending)
	}
	waitAwaiting(t, tm, key)

	first, err := tm.Attach(ctx, key, false, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	var one screen
	go one.collect(first)
	one.wait(t, "›")
	if _, err := first.Write([]byte("line of the first writer\r")); err != nil {
		t.Fatal(err)
	}
	one.wait(t, `received "line of the first writer"`)

	// Takeover: the new writer attaches at its own size and resizes the window.
	second, err := tm.Attach(ctx, key, false, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close() //nolint:errcheck // test cleanup
	var two screen
	go two.collect(second)
	two.wait(t, "line of the first writer")
	two.wait(t, "›")
	_ = first.Close()
	if err := tm.ResizeWindow(ctx, key, 80, 24); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Write([]byte("line of the second writer\r")); err != nil {
		t.Fatal(err)
	}
	two.wait(t, `received "line of the second writer"`)
	replay, err := tm.Capture(ctx, key)
	if err != nil || !bytes.Contains(replay, []byte("line of the first writer")) || !bytes.Contains(replay, []byte("line of the second writer")) {
		t.Fatalf("replay after the takeover: %v\n%s", err, replay)
	}
	if err := tm.Stop(ctx, key); err != nil {
		t.Fatal(err)
	}
}

// TestTmuxPassesTheSessionEnvironment: the variables of a start reach the
// program, with new-session -e (tmux 3.2+) or env(1) before it, and the
// server configuration loads without errors on this tmux (an unknown option
// would show as a view mode to the first client).
func TestTmuxPassesTheSessionEnvironment(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	key := "a2b2c3d4e5f6a7b8"
	out := filepath.Join(t.TempDir(), "env.txt")
	argv := []string{"/bin/sh", "-c", `printf '%s|%s' "$BW_PROBE" "$BW_OTHER" > ` + out + `; sleep 300`}
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: argv, Env: []string{"BW_PROBE=ok", "BW_OTHER=a b=c"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for deadline := time.Now().Add(5 * time.Second); len(got) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the program never wrote its environment")
		}
		got, _ = os.ReadFile(out)
	}
	if string(got) != "ok|a b=c" {
		t.Fatalf("program environment = %q", got)
	}
	viewer, err := tm.Attach(ctx, key, true, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close() //nolint:errcheck // test cleanup
	var seen screen
	go seen.collect(viewer)
	time.Sleep(500 * time.Millisecond)
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if strings.Contains(seen.buf.String(), "invalid option") || strings.Contains(seen.buf.String(), "unknown") {
		t.Fatalf("the first client is shown a configuration error: %q", seen.buf.String())
	}
}

// waitPhase polls the reported live session until its phase and liveness match.
func waitPhase(t *testing.T, tm *worksession.Tmux, key, phase string, alive bool) orchLive {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		live, err := tm.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range live {
			if l.Key == key && l.Phase == phase && l.Alive == alive {
				return orchLive{phase: l.Phase, alive: l.Alive, code: l.AgentExitCode}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("session %s never reached phase %s (alive %v)", key, phase, alive)
	return orchLive{}
}

type orchLive struct {
	phase string
	alive bool
	code  *int
}

// TestTmuxAgentExitOpensTheShellAndLeavingItEndsTheSession: owner decision of
// 5 Oct 2026. The agent exits → the same pane runs a shell with a hint, the
// host reports the shell phase with the exit code, a queued start task is
// never typed there; raw keys (arrows, Ctrl+C) reach the shell; `agent` runs
// the same CLI again; leaving the shell ends the pane.
func TestTmuxAgentExitOpensTheShellAndLeavingItEndsTheSession(t *testing.T) {
	if _, err := os.Stat(worksession.Shell); err != nil {
		t.Skip("no " + worksession.Shell)
	}
	tm := newTmux(t)
	ctx := context.Background()
	key := "e7b2c3d4e5f6a7b8"
	start(t, tm, key, "first task")
	writer, err := tm.Attach(ctx, key, false, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close() //nolint:errcheck // test cleanup
	var seen screen
	go seen.collect(writer)
	seen.wait(t, `received "first task"`)
	if live := waitPhase(t, tm, key, "agent", true); live.code != nil {
		t.Fatalf("agent phase carries an exit code %v", *live.code)
	}

	if _, err := writer.Write([]byte("/exit\r")); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "Агент завершился (код 0)")
	seen.wait(t, "`agent`")
	live := waitPhase(t, tm, key, "shell", true)
	if live.code == nil || *live.code != 0 {
		t.Fatalf("shell phase exit code = %v, want 0", live.code)
	}
	if r, err := tm.Readiness(ctx, key); err != nil || r != ports.InputClosed {
		t.Fatalf("readiness in the shell = %v, %v; a start task must never be typed into the shell", r, err)
	}

	// A command runs in the session's folder; the up arrow recalls it.
	if _, err := writer.Write([]byte("echo shell-$((6*7)) in $PWD\r")); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "shell-42 in /tmp")
	if _, err := writer.Write([]byte("\x1b[A\r")); err != nil {
		t.Fatal(err)
	}
	waitCount(t, &seen, "shell-42 in /tmp", 2)
	// Ctrl+C interrupts a foreground command and leaves the shell.
	if _, err := writer.Write([]byte("sleep 30\r")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := writer.Write([]byte("\x03")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("echo after-interrupt-$?\r")); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "after-interrupt-130")

	// `agent` runs the same CLI again; its exit returns to the shell.
	if _, err := writer.Write([]byte("agent\r")); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "Breans fake agent «Ada»")
	waitPhase(t, tm, key, "agent", true)
	if _, err := writer.Write([]byte("again\r")); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, `received "again"`)
	if _, err := writer.Write([]byte("/exit\r")); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, tm, key, "shell", true)

	// Leaving the shell ends the pane: the host reports it as exited.
	if _, err := writer.Write([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, tm, key, "agent", false)
}

func waitCount(t *testing.T, s *screen, want string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := strings.Count(s.buf.String(), want)
		s.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("screen never showed %q %d times", want, n)
}

func TestParseShellTitle(t *testing.T) {
	t.Parallel()
	for title, want := range map[string]struct {
		code  int
		shell bool
	}{
		worksession.ShellTitle(0): {0, true}, worksession.ShellTitle(130): {130, true}, "breans:shell:x": {0, true},
		"breans:agent": {0, false}, "✳ Claude Code": {0, false}, "": {0, false}, worksession.AwaitingInputTitle: {0, false},
	} {
		code, shell := worksession.ParseShellTitle(title)
		if code != want.code || shell != want.shell {
			t.Fatalf("ParseShellTitle(%q) = %d, %v; want %+v", title, code, shell, want)
		}
	}
}

// TestShellEnvKeepsTheAgentAndDropsInheritedHooks: the shell gets the CLI
// argv and the exported `agent`, and no inherited prompt hook or rc file.
func TestShellEnvKeepsTheAgentAndDropsInheritedHooks(t *testing.T) {
	t.Parallel()
	env, err := worksession.ShellEnv([]string{"HOME=/h", "PROMPT_COMMAND=evil", "BASH_ENV=/x", "BREANS_AGENT_ARGV=old"}, []string{"/opt/codex", "--no-daemon"}, 3, []string{"/opt/it's", "agent-again"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{"HOME=/h", `BREANS_AGENT_ARGV=["/opt/codex","--no-daemon"]`, "BREANS_AGENT_EXIT=3", `BASH_FUNC_agent%%=() {  '/opt/it'\''s' 'agent-again'; BREANS_AGENT_EXIT=$?; return $BREANS_AGENT_EXIT; }`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("shell env lacks %q:\n%s", want, joined)
		}
	}
	for _, gone := range []string{"PROMPT_COMMAND=evil", "BASH_ENV=", "BREANS_AGENT_ARGV=old"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("shell env keeps %q", gone)
		}
	}
}

// TestTmuxStartTaskQueuedWhenTheAgentExitsNeverRunsInTheShell: the start
// task is pasted while the CLI shows its prompt, but the CLI exits without
// reading it; the bytes still waiting in the terminal are discarded before
// the shell starts, so the shell never runs the task as a command.
func TestTmuxStartTaskQueuedWhenTheAgentExitsNeverRunsInTheShell(t *testing.T) {
	if _, err := os.Stat(worksession.Shell); err != nil {
		t.Skip("no " + worksession.Shell)
	}
	tm := newTmux(t)
	ctx := context.Background()
	key := "e8b2c3d4e5f6a7b8"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "task-ran")
	argv := worksession.AgentShellArgv(self, []string{self, worksession.FakeSessionCommand, "--agent", "Ada", "--exit-unread", "1500ms"})
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: argv, Input: []byte("touch " + marker), Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if r, err := tm.Readiness(ctx, key); err == nil && r == ports.InputReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake agent never showed its prompt")
		}
	}
	if err := tm.Deliver(ctx, key); err != nil {
		t.Fatalf("the task was not queued while the prompt showed: %v", err)
	}
	writer, err := tm.Attach(ctx, key, false, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close() //nolint:errcheck // test cleanup
	var seen screen
	go seen.collect(writer)
	waitPhase(t, tm, key, "shell", true)
	if _, err := writer.Write([]byte("echo shell-alive\r")); err != nil {
		t.Fatal(err)
	}
	seen.wait(t, "shell-alive")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the shell ran the queued start task (%v)", err)
	}
	if r, err := tm.Readiness(ctx, key); err != nil || r != ports.InputClosed {
		t.Fatalf("readiness in the shell = %v, %v", r, err)
	}
}

// TestTmuxPassesAProgramsCopyAndNeverAnswersAClipboardQuery: a program's own
// copy (OSC 52, as Codex's "ctrl+c copy" sends it) reaches the attached
// client — the PTY the host worker relays — as ordinary output, so the
// browser can put it into the clipboard (09 §17). Another session that asks
// for the clipboard (an OSC 52 query) again and again while the copies come
// never gets one: every session has a tmux server of its own, so no paste
// buffer and no answer is shared.
func TestTmuxPassesAProgramsCopyAndNeverAnswersAClipboardQuery(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	dir := t.TempDir()
	trigger, reply := filepath.Join(dir, "go"), filepath.Join(dir, "reply")
	copier := "e1e2e3e4e5e6e7e8"
	copyArgv := []string{"/bin/sh", "-c", `while [ ! -e ` + trigger + ` ]; do sleep 0.05; done; i=0; while [ $i -lt 100 ]; do printf '\033]52;c;%s\007' c2VjcmV0LWNvcHk=; sleep 0.05; i=$((i+1)); done; sleep 300`}
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: copier, Dir: "/tmp", Argv: copyArgv, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	writer, err := tm.Attach(ctx, copier, false, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close() //nolint:errcheck // test cleanup
	var seen screen
	go seen.collect(writer)

	// The other session asks for the clipboard forty times, a tenth of a second apart, and keeps every answer.
	reader := "f1f2f3f4f5f6f7f8"
	readArgv := []string{"/bin/sh", "-c", `while [ ! -e ` + trigger + ` ]; do sleep 0.05; done; stty raw -echo min 0 time 1; i=0; while [ $i -lt 40 ]; do printf '\033]52;c;?\007'; dd bs=256 count=1 2>/dev/null >> ` + reply + `.tmp; i=$((i+1)); done; mv ` + reply + `.tmp ` + reply + `; sleep 300`}
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: reader, Dir: "/tmp", Argv: readArgv, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	if mine, theirs := worksession.SocketOf(tm, copier), worksession.SocketOf(tm, reader); mine == theirs {
		t.Fatalf("both sessions run on one tmux server %s", mine)
	}
	if err := os.WriteFile(trigger, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// tmux 3.1 sends no selection letter ("52;;"), newer ones the program's own ("52;c;").
	seen.wait(t, "c2VjcmV0LWNvcHk=\a")
	seen.mu.Lock()
	forwarded := regexp.MustCompile(`\x1b\]52;c?;c2VjcmV0LWNvcHk=\a`).MatchString(seen.buf.String())
	seen.mu.Unlock()
	if !forwarded {
		t.Fatalf("the attached client got no OSC 52 copy: %q", seen.buf.String())
	}
	var got []byte
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if got, err = os.ReadFile(reply); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the querying program never finished its reads")
		}
	}
	if bytes.Contains(got, []byte("c2VjcmV0LWNvcHk=")) {
		t.Fatalf("another session read the copy through an OSC 52 query: %q", got)
	}
}

// TestTmuxDeliverThatFailsLeavesNoBuffer: the start task is loaded into a
// named paste buffer of the session's server; when the paste does not
// happen — the shell has the pane, or the program already exited — the
// buffer is gone too, so no OSC 52 query can read the task later.
func TestTmuxDeliverThatFailsLeavesNoBuffer(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	buffers := func(key string) string {
		out, _ := exec.Command("tmux", "-S", worksession.SocketOf(tm, key), "list-buffers", "-F", "#{buffer_name}:#{buffer_sample}").CombinedOutput()
		return string(out)
	}
	shell := "b1b2b3b4b5b6b7b8"
	shellArgv := []string{"/bin/sh", "-c", `printf '\033]2;breans:shell:0\007'; sleep 300`}
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: shell, Dir: "/tmp", Argv: shellArgv, Input: []byte("secret start task"), Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, tm, shell, "shell", true)
	if err := tm.Deliver(ctx, shell); !errors.Is(err, ports.ErrInputClosed) {
		t.Fatalf("delivery into the shell = %v, want ErrInputClosed", err)
	}
	if out := buffers(shell); strings.Contains(out, "bw-"+shell) || strings.Contains(out, "secret") {
		t.Fatalf("the task buffer outlived a refused delivery: %q", out)
	}

	exited := "c1c2c3c4c5c6c7c8"
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: exited, Dir: "/tmp", Argv: []string{"/bin/sh", "-c", "exit 3"}, Input: []byte("secret start task"), Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, tm, exited, "agent", false)
	if err := tm.Deliver(ctx, exited); err == nil {
		t.Fatal("delivery into an exited program succeeded")
	}
	if out := buffers(exited); strings.Contains(out, "secret") {
		t.Fatalf("the task buffer outlived a failed delivery: %q", out)
	}
}

// TestTmuxEverySessionOwnsItsServer: each session runs on a server of its
// own; a new adapter on the same state directory (a restarted host worker)
// finds every living session by its socket, a session of the shared server
// of an earlier version included; Stop ends exactly the stopped session's
// server and never the shared one while it has other sessions.
func TestTmuxEverySessionOwnsItsServer(t *testing.T) {
	tm := newTmux(t)
	ctx := context.Background()
	one, two := "d1d2d3d4d5d6d7d8", "d9d8d7d6d5d4d3d2"
	for _, key := range []string{one, two} {
		if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: []string{"/bin/sh", "-c", "sleep 300"}, Cols: 80, Rows: 24}); err != nil {
			t.Fatal(err)
		}
	}
	// Two sessions of an earlier version on the shared server.
	legacy := worksession.LegacySocket(tm)
	oldOne, oldTwo := "a9a8a7a6a5a4a3a2", "a1a1a1a1a1a1a1a1"
	for _, key := range []string{oldOne, oldTwo} {
		if out, err := exec.Command("tmux", "-S", legacy, "-f", worksession.ConfigFile(tm), "new-session", "-d", "-s", "bw-"+key, "-x", "80", "-y", "24", "--", "/bin/sh", "-c", "sleep 300").CombinedOutput(); err != nil {
			t.Fatalf("shared server: %v %s", err, out)
		}
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", legacy, "kill-server").Run() })
	sockets := map[string]string{}
	for _, key := range []string{one, two, oldOne} {
		sockets[key] = worksession.SocketOf(tm, key)
	}
	if sockets[one] == sockets[two] || sockets[oldOne] != legacy {
		t.Fatalf("sockets = %v, want one per session and the shared one for the earlier sessions", sockets)
	}

	restarted, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: filepath.Dir(sockets[one]), Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=/tmp"}})
	if err != nil {
		t.Fatal(err)
	}
	keys := func() []string {
		live, err := restarted.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range live {
			out = append(out, l.Key)
		}
		slices.Sort(out)
		return out
	}
	if got, want := keys(), []string{oldTwo, oldOne, one, two}; !slices.Equal(got, sortedKeys(want)) {
		t.Fatalf("a restarted adapter lists %v, want %v", got, sortedKeys(want))
	}
	if _, err := restarted.Capture(ctx, oldOne); err != nil {
		t.Fatalf("capture of a session on the shared server: %v", err)
	}

	if err := restarted.Stop(ctx, one); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("tmux", "-S", sockets[one], "has-session").Run(); err == nil {
		t.Fatal("the stopped session's server still runs")
	}
	if _, err := os.Lstat(sockets[one]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stopped session's socket is left behind: %v", err)
	}
	if err := restarted.Stop(ctx, oldOne); err != nil {
		t.Fatal(err)
	}
	if got := keys(); !slices.Equal(got, sortedKeys([]string{oldTwo, two})) {
		t.Fatalf("after two stops the adapter lists %v, want the other two", got)
	}
	if err := exec.Command("tmux", "-S", sockets[two], "has-session", "-t", "=bw-"+two).Run(); err != nil {
		t.Fatalf("stopping another session ended this one's server: %v", err)
	}
}

func sortedKeys(keys []string) []string {
	out := slices.Clone(keys)
	slices.Sort(out)
	return out
}

// TestTmuxListSkipsBrokenServersAndRemovesStaleSockets: after a reboot or a
// crash the sockets of gone servers stay in the directory. List removes such
// a socket of its own once it is older than a few seconds — never a fresh
// one, which may belong to a server being started. A server that cannot be
// read (here: a socket something else serves) is logged, hides no other
// session and its own session stays alive in the list — with the state last
// read from it, or as a running agent when none was read — because the
// orchestrator ends a session the host does not report. The shared socket
// of earlier versions is never removed.
func TestTmuxListSkipsBrokenServersAndRemovesStaleSockets(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwt")
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&lockedWriter{w: &logged, mu: &logMu}, nil))
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir, Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + dir}, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	live := "e9e8e7e6e5e4e3e2"
	t.Cleanup(func() {
		_ = tm.Stop(context.Background(), live)
		_ = os.RemoveAll(dir)
	})
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: live, Dir: "/tmp", Argv: []string{"/bin/sh", "-c", "sleep 300"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}

	// A socket some other program serves: it accepts and hangs up, tmux cannot read it.
	foreign := worksession.SocketOf(tm, "f0f0f0f0f0f0f0f0")
	listener, err := net.Listen("unix", foreign)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close() //nolint:errcheck // test cleanup
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	// Sockets whose servers are gone: one left long ago, one just now.
	deadSocket := func(key string, age time.Duration) string {
		path := worksession.SocketOf(tm, key)
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		l.SetUnlinkOnClose(false)
		_ = l.Close()
		then := time.Now().Add(-age)
		if err := os.Chtimes(path, then, then); err != nil {
			t.Fatal(err)
		}
		return path
	}
	old := deadSocket("0a0a0a0a0a0a0a0a", time.Hour)
	fresh := deadSocket("0b0b0b0b0b0b0b0b", 0)
	// The shared socket of an earlier version, its server gone too.
	legacy := worksession.LegacySocket(tm)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: legacy, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	_ = l.Close()
	if err := os.Chtimes(legacy, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	sessions, err := tm.List(ctx)
	if err != nil {
		t.Fatalf("one unreadable server failed the whole list: %v", err)
	}
	byKey := map[string]orch.LiveWorkSession{}
	for _, l := range sessions {
		byKey[l.Key] = l
	}
	if len(sessions) != 2 || !byKey[live].Alive || byKey[live].Phase != orch.WorkPhaseAgent {
		t.Fatalf("list = %+v, want the live session and the unreadable one", sessions)
	}
	if l := byKey["f0f0f0f0f0f0f0f0"]; !l.Alive || l.Phase != orch.WorkPhaseAgent || l.AwaitingInput || l.AgentExitCode != nil {
		t.Fatalf("a session of an unreadable server never read before = %+v, want a running agent", l)
	}
	logMu.Lock()
	warned := strings.Contains(logged.String(), "work session server unreadable") && strings.Contains(logged.String(), filepath.Base(foreign))
	logMu.Unlock()
	if !warned {
		t.Fatalf("the unreadable server was not logged: %q", logged.String())
	}
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an old socket without a server was kept: %v", err)
	}
	for _, kept := range []string{fresh, foreign, legacy} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("%s was removed: %v", filepath.Base(kept), err)
		}
	}

	// A session read before keeps its last state while its server cannot be read: here the shell
	// phase with the agent's exit code, while something else answers at its socket.
	shell := "e1e1e1e1e1e1e1e1"
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: shell, Dir: "/tmp", Argv: []string{"/bin/sh", "-c", `printf '\033]2;breans:shell:7\007'; sleep 300`}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	waitPhase(t, tm, shell, "shell", true)
	own := worksession.SocketOf(tm, shell)
	moved := own + ".moved"
	if err := os.Rename(own, moved); err != nil {
		t.Fatal(err)
	}
	impostor, err := net.Listen("unix", own)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := impostor.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	sessions, err = tm.List(ctx)
	_ = impostor.Close()
	if err := os.Rename(moved, own); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tm.Stop(context.Background(), shell) })
	if err != nil {
		t.Fatal(err)
	}
	var last *orch.LiveWorkSession
	for i := range sessions {
		if sessions[i].Key == shell {
			last = &sessions[i]
		}
	}
	if last == nil || !last.Alive || last.Phase != orch.WorkPhaseShell || last.AgentExitCode == nil || *last.AgentExitCode != 7 {
		t.Fatalf("a session of an unreadable server = %+v, want its last read state (shell, exit 7)", last)
	}
}

// lockedWriter serialises the log writes of concurrent tests.
type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// TestTmuxStartFailureAfterCreationEndsTheSession: a start refused after its
// session exists (the first input cannot be written) returns the error and
// leaves no pane behind, so the caller's payload cleanup cannot race a live one.
func TestTmuxStartFailureAfterCreationEndsTheSession(t *testing.T) {
	tm := newTmux(t)
	const key = "a1b2c3d4e5f6a7b9"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := worksession.Launcher{Fake: true, Self: self}.Launch(ws1.StartArgs{Key: key, AgentName: "Ada", Task: "task"}, "/tmp", "/home", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tm.Briefs(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tm.Briefs(), 0o700) })
	err = tm.Start(context.Background(), ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: launch.Argv, Input: launch.Input, Cols: 100, Rows: 30})
	if err == nil {
		t.Fatal("a start whose pending input cannot be written succeeded")
	}
	live, err := tm.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range live {
		if l.Key == key {
			t.Fatal("the session of a refused start is still running")
		}
	}
}

// TestTmuxCreationKilledAfterThePaneExistsEndsTheSession: the client of
// new-session is killed after the server has created the pane (a wrapper
// binary creates it with the real tmux, then blocks, and the caller cancels
// once the marker shows that). The start returns the error and leaves no pane.
func TestTmuxCreationKilledAfterThePaneExistsEndsTheSession(t *testing.T) {
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	// Socket paths are short; the state directory is not under t.TempDir.
	dir, err := os.MkdirTemp("/tmp", "bwk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	marker := filepath.Join(dir, "created")
	wrapper := filepath.Join(dir, "tmux-wrapper")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = new-session ]; then\n" +
		"    '" + realTmux + "' \"$@\" || exit $?\n" +
		"    : > '" + marker + "'\n" +
		"    exec sleep 300\n" +
		"  fi\n" +
		"done\n" +
		"exec '" + realTmux + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	tm, err := worksession.New(worksession.Config{Bin: wrapper, StateDir: dir, Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + dir}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		live, _ := tm.List(context.Background())
		for _, l := range live {
			_ = tm.Stop(context.Background(), l.Key)
		}
	})
	const key = "a1b2c3d4e5f6a7ba"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: []string{"/bin/sleep", "300"}, Cols: 100, Rows: 30})
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the wrapper never created the pane")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a killed creation reported success")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("start did not return after its client was killed")
	}
	live, err := tm.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range live {
		if l.Key == key {
			t.Fatal("the pane of a killed creation is still running")
		}
	}
}

// TestTmuxCanceledRestartLeavesTheLiveSessionRunning: a second start of a key
// whose session is alive, made with a cancelled context, is refused with the
// error and never touches the running session.
func TestTmuxCanceledRestartLeavesTheLiveSessionRunning(t *testing.T) {
	tm := newTmux(t)
	const key = "a1b2c3d4e5f6a7bc"
	spec := ports.WorkSessionSpec{Key: key, Dir: "/tmp", Argv: []string{"/bin/sleep", "300"}, Cols: 100, Rows: 30}
	if err := tm.Start(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tm.Start(ctx, spec); err == nil {
		t.Fatal("a start with a cancelled context succeeded")
	}
	live, err := tm.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range live {
		if l.Key == key {
			return
		}
	}
	t.Fatal("the running session was ended by a cancelled restart")
}

// TestTmuxStartFailureWithAnUnprovenUnitReportsTheRecoveryError: a start refused after its
// pane exists (the first input cannot be written) ends the pane, and when the isolation
// cannot prove the unit stopped, the start error carries that unproven stop so the host can
// hold the principal before it returns the refusal (G5).
func TestTmuxStartFailureWithAnUnprovenUnitReportsTheRecoveryError(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "bwr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	const key = "a1b2c3d4e5f6a7ba"
	probe := &isolationProbe{failStop: &ports.RecoveryError{Turn: "0123456789abcdef0123456789abcdef"}}
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: dir + "/tmux", Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}, Isolation: probe})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tm.Briefs(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tm.Briefs(), 0o700) })
	err = tm.Start(context.Background(), ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Input: []byte("task"), Cols: 80, Rows: 24})
	if err == nil {
		t.Fatal("a start whose pending input cannot be written succeeded")
	}
	if !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("the refused start must carry the unproven stop: %v", err)
	}
	if !slices.Contains(probe.stopped, key) {
		t.Fatalf("the unit of the refused start was not stopped: %v", probe.stopped)
	}
}

// failingTmux builds a Tmux whose tmux binary is a wrapper: a subcommand named in failing exits 1
// with an error that is neither "no server" nor "can't find session" (an unknown state), once the
// marker file exists when afterNewSession is set; everything else runs the real tmux. The
// isolation probe's Stop fails with an unproven-unit error. The returned cleanup tmux ends what
// the test leaves.
func failingTmux(t *testing.T, failing []string, afterNewSession bool) (tm *worksession.Tmux, probe *isolationProbe, dir string) {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	dir, err = os.MkdirTemp("/tmp", "bwf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	marker := filepath.Join(dir, "created")
	script := "#!/bin/sh\nfor a in \"$@\"; do\n  case \"$a\" in\n"
	condition := "true"
	if afterNewSession {
		condition = "[ -e '" + marker + "' ]"
	}
	for _, sub := range failing {
		script += "    " + sub + ")\n      if " + condition + "; then echo 'tmux: boom' >&2; exit 1; fi ;;\n"
	}
	if afterNewSession {
		script += "    new-session)\n      '" + realTmux + "' \"$@\" || exit $?\n      : > '" + marker + "'\n      echo 'tmux: boom' >&2; exit 1 ;;\n"
	}
	script += "  esac\ndone\nexec '" + realTmux + "' \"$@\"\n"
	wrapper := filepath.Join(dir, "tmux-wrapper")
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	probe = &isolationProbe{failStop: &ports.RecoveryError{Turn: "0123456789abcdef0123456789abcdef"}}
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + dir}
	tm, err = worksession.New(worksession.Config{Bin: wrapper, StateDir: dir + "/tmux", Env: env, Isolation: probe})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clean, err := worksession.New(worksession.Config{Bin: realTmux, StateDir: dir + "/tmux", Env: env})
		if err != nil {
			return
		}
		live, _ := clean.List(context.Background())
		for _, l := range live {
			_ = clean.Stop(context.Background(), l.Key)
		}
	})
	return tm, probe, dir
}

// H4: tmux commands that fail for another reason than a missing session leave the pane in an
// unknown state, which is not a finished cleanup: Stop still stops the unit, asks for the proof,
// and reports the unproven stop next to the tmux error.
func TestStopStillProvesTheUnitWhenTmuxFails(t *testing.T) {
	for _, failing := range []string{"display-message", "kill-session"} {
		t.Run(failing, func(t *testing.T) {
			tm, probe, dir := failingTmux(t, []string{failing}, false)
			const key = "a1b2c3d4e5f6a7bb"
			ctx := context.Background()
			if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24}); err != nil {
				t.Fatal(err)
			}
			err := tm.Stop(ctx, key)
			if err == nil || !errors.Is(err, ports.ErrCredentialRecovery) {
				t.Fatalf("Stop after a %s failure = %v, want the unproven stop", failing, err)
			}
			if !slices.Contains(probe.stopped, key) {
				t.Fatalf("the unit was not stopped after a %s failure: %v", failing, probe.stopped)
			}
		})
	}
}

// H4: a creation that fails after the server made the pane, whose has-session probe then fails
// without saying the session is missing, still ends the session and proves the unit.
func TestFailedCreationWithAnUnknownProbeStillProvesTheUnit(t *testing.T) {
	tm, probe, dir := failingTmux(t, []string{"has-session"}, true)
	const key = "a1b2c3d4e5f6a7bc"
	err := tm.Start(context.Background(), ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24})
	if err == nil || !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("a failed creation with an unknown probe = %v, want the unproven stop", err)
	}
	if !slices.Contains(probe.stopped, key) {
		t.Fatalf("the unit of the failed creation was not stopped: %v", probe.stopped)
	}
}

// simLauncher is the root launcher's rule for a turn without a record (I3): complete answers
// "absent" only after it has written a tombstone for the turn, and a later dispatch of a
// tombstoned turn is refused.
type simLauncher struct {
	mu         sync.Mutex
	records    map[string]bool
	tombstones map[string]bool
}

func newSimLauncher() *simLauncher {
	return &simLauncher{records: map[string]bool{}, tombstones: map[string]bool{}}
}

// complete is Launcher.Recover: a turn without a record is proven only through its tombstone.
func (l *simLauncher) complete(turn string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.records[turn] {
		l.tombstones[turn] = true
	}
	return nil
}

// dispatch is the late wrapper reaching the launcher.
func (l *simLauncher) dispatch(turn string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tombstones[turn] {
		return errors.New("turn was declared absent")
	}
	l.records[turn] = true
	return nil
}

// I3: the new-session client timed out (the pane may exist), the cleanup of tmux fails at every
// step, and the launcher answers "absent" for a turn whose wrapper has not dispatched yet. The
// start is refused with the tmux errors, the launcher holds a tombstone, and the late wrapper's
// dispatch is refused: nothing runs in the principal's folder afterwards.
func TestDelayedWrapperAfterAFailedCreationCannotDispatchOnceAbsentWasAnswered(t *testing.T) {
	tm, probe, dir := failingTmux(t, []string{"has-session", "display-message", "kill-session", "kill-server"}, true)
	launcher := newSimLauncher()
	probe.stopFn = func(key string) error { return launcher.complete(key) }
	const key = "a1b2c3d4e5f6a7bd"
	err := tm.Start(context.Background(), ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24})
	if err == nil {
		t.Fatal("a failed creation must be refused")
	}
	if !slices.Contains(probe.stopped, key) {
		t.Fatalf("the unit was not asked for its completion proof: %v", probe.stopped)
	}
	if lateErr := launcher.dispatch(key); lateErr == nil {
		t.Fatal("the late wrapper dispatched a turn the launcher had declared absent")
	}
}

// I3: a kill-server that fails is not hidden by Stop.
func TestStopReportsAKillServerFailure(t *testing.T) {
	tm, probe, dir := failingTmux(t, []string{"kill-server"}, false)
	probe.failStop = nil
	const key = "a1b2c3d4e5f6a7be"
	ctx := context.Background()
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	if err := tm.Stop(ctx, key); err == nil {
		t.Fatal("a failed kill-server must be reported")
	}
	if !slices.Contains(probe.stopped, key) {
		t.Fatalf("the unit was not stopped: %v", probe.stopped)
	}
}

// J4: a pane check that fails during a paste removes the session by the stop-and-prove path: the
// unit is stopped and its proof asked for, and a missing proof is reported as the unproven stop
// that the host turns into a recovery hold (through Type and Deliver alike).
func TestPasteWithAFailingPaneCheckProvesTheUnit(t *testing.T) {
	tm, probe, dir := failingTmux(t, []string{"display-message"}, false)
	const key = "a1b2c3d4e5f6a7bf"
	ctx := context.Background()
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: dir, Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	probe.mu.Lock()
	before := len(probe.stopped)
	probe.mu.Unlock()
	err := tm.Type(ctx, key, []byte("hello"))
	if err == nil || !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("Type after a failing pane check = %v, want the unproven stop", err)
	}
	probe.mu.Lock()
	after := len(probe.stopped)
	probe.mu.Unlock()
	if after <= before || !slices.Contains(probe.stopped, key) {
		t.Fatalf("the unit was not stopped by the paste's cleanup: %v", probe.stopped)
	}
}
