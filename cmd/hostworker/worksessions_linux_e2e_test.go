//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownlogin"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The tests below run only inside the disposable Linux/systemd container of
// worksession_linux_isolation_smoke.py of the server repository, as the host
// worker's user (threads) on a host provisioned by provision.sh. The root
// side of that smoke answers the checkpoints written here and checks, from
// outside the unit, what a process of the session can and cannot reach.
// HOSTWORKER_WS_E2E is the checkpoint directory; HOSTWORKER_WS_STUB is the
// pinned stand-in CLI (a local interactive program; no provider is called).

const (
	e2eHost      = "viena"
	e2ePrincipal = e2eHost + "-codex"
	e2eState     = "/var/lib/threads-host"
)

// e2eEnv returns the checkpoint directory and the stand-in CLI, or skips.
func e2eEnv(t *testing.T) (dir, stub string) {
	t.Helper()
	dir, stub = os.Getenv("HOSTWORKER_WS_E2E"), os.Getenv("HOSTWORKER_WS_STUB")
	if dir == "" || stub == "" {
		t.Skip("needs the Linux/systemd container of worksession_linux_isolation_smoke.py")
	}
	return dir, stub
}

// checkpoint publishes data for the root side and waits for its verdict.
func checkpoint(t *testing.T, dir, name string, data map[string]any) {
	t.Helper()
	data["pid"] = os.Getpid()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "cp-"+name+".tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "cp-"+name+".json")); err != nil {
		t.Fatal(err)
	}
	ack := filepath.Join(dir, "ack-"+name)
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		if verdict, err := os.ReadFile(ack); err == nil {
			if string(verdict) != "ok" {
				t.Fatalf("checkpoint %s: %s", name, verdict)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("checkpoint %s: no verdict", name)
}

// e2ePrincipalsRoot is the HOST_PRINCIPALS_ROOT of the harness: the principal store the
// provisioned launcher accepts login folders from (HOSTWORKER_WS_PRINCIPALS overrides it).
func e2ePrincipalsRoot() string {
	if root := os.Getenv("HOSTWORKER_WS_PRINCIPALS"); root != "" {
		return root
	}
	return "/var/lib/threads-agent/principals"
}

func e2eBase(stub string) (cfg config.HostWorkerConfig, base []string) {
	cfg = config.HostWorkerConfig{
		HostID: e2eHost, OrchURL: "http://127.0.0.1:9", CodexBin: stub, ClaudeBin: "/nonexistent/claude",
		AgentSudo: "/usr/bin/sudo", AgentLauncher: "/usr/local/lib/threads-agent/launch",
		PrincipalsRoot: e2ePrincipalsRoot(),
	}
	return cfg, []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
}

func e2eSigner(t *testing.T) *serviceauth.MachineSigner {
	t.Helper()
	signer, err := serviceauth.NewMachineSigner(bytes.Repeat([]byte("k"), 32), serviceauth.HostIssuer(e2eHost), serviceauth.AudienceOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// e2eVersions are the pinned CLI versions whose journals the host reads.
func e2eVersions() map[string]string {
	return map[string]string{"codex": "0.159.2", "claude": "2.1.285"}
}

func e2ePrincipals() []ports.PrincipalInfo {
	return []ports.PrincipalInfo{{ID: e2ePrincipal, Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}
}

// e2eStart sends the start command exactly as the host inbox does and
// returns the failure reason ("" when it completed).
func e2eStart(ws *hostworker.WorkSessions, key, task string) string {
	args, _ := json.Marshal(ws1.StartArgs{SessionID: "e2e-" + key[:8], Key: key, Executor: "codex", Task: task, Profile: "read"})
	return e2eCommand(ws, ports.HostCommand{PrincipalID: e2ePrincipal, Kind: ws1.CommandStart, Args: args})
}

func e2eStop(ws *hostworker.WorkSessions, key string) string {
	args, _ := json.Marshal(ws1.KeyArgs{SessionID: "e2e-" + key[:8], Key: key})
	return e2eCommand(ws, ports.HostCommand{PrincipalID: e2ePrincipal, Kind: ws1.CommandStop, Args: args})
}

func e2eCommand(ws *hostworker.WorkSessions, cmd ports.HostCommand) string {
	var last ports.HostCommandUpdate
	ws.Handle(context.Background(), cmd, func(u ports.HostCommandUpdate) { last = u })
	if last.State == ports.CommandCompleted {
		return ""
	}
	return last.Reason
}

func e2eKey(seed string) string {
	sum := sha256.Sum256([]byte(seed + time.Now().String()))
	return hex.EncodeToString(sum[:16])
}

// waitFile returns the content of path once the session program wrote it.
func waitFile(t *testing.T, path string) []byte {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			return raw
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("session program wrote no %s", path)
	return nil
}

// TestWorkSessionsE2ESharedHostRefusesRealWithoutAgentUser: V1 item 1.
func TestWorkSessionsE2ESharedHostRefusesRealWithoutAgentUser(t *testing.T) {
	dir, stub := e2eEnv(t)
	t.Setenv("HOST_WORK_SESSIONS_REAL", "true")
	cfg, base := e2eBase(stub)
	state := t.TempDir()
	vault := ownlogin.New(e2ePrincipal)
	ws, err := newWorkSessions(cfg, state, e2eSigner(t), nil, e2ePrincipals(), vault, base, e2eVersions(), nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil || ws == nil {
		t.Fatalf("work sessions: %v %v", ws, err)
	}
	key := e2eKey("shared")
	if reason := e2eStart(ws, key, "task"); reason != "isolation_required" {
		t.Fatalf("shared host without HOST_AGENT_USER: reason %q, want isolation_required", reason)
	}
	out, _ := exec.Command("tmux", "-S", filepath.Join(state, "tmux", "s"), "list-sessions").CombinedOutput()
	if strings.Contains(string(out), "bw-"+key) {
		t.Fatalf("a session was started despite the refusal: %s", out)
	}
	checkpoint(t, dir, "shared-refused", map[string]any{"key": key})
}

// e2eIsolatedHost wires the real hostworker work sessions of a provisioned
// shared host: agent isolation, the encrypted credential vault on tmpfs.
// e2eFolders opens the login folders under the harness's principals root and seeds
// each principal once, as the one-time migration would. A login already present in
// the store is kept, so repeated runs share it.
func e2eFolders(t *testing.T, principalsRoot string, layout map[string][]string, seed map[string]map[string][]byte) *loginfolder.Store {
	t.Helper()
	folders, err := loginfolder.New(context.Background(), loginfolder.Config{Root: principalsRoot, Migrated: filepath.Join(t.TempDir(), "login-migration"), Files: layout, Shared: true, IDs: idgen.NewRandom()})
	if err != nil {
		t.Fatal(err)
	}
	for principal, files := range seed {
		if version, err := folders.Version(context.Background(), principal); err == nil && version != "" {
			continue
		}
		if _, err := folders.Migrate(context.Background(), principal, "e2e-"+principal, files); err != nil {
			t.Fatal(err)
		}
	}
	return folders
}

func e2eIsolatedHost(t *testing.T, stub string) (*hostworker.WorkSessions, *agentlauncher.Launcher, *loginfolder.Store, []string) {
	t.Helper()
	t.Setenv("HOST_WORK_SESSIONS_REAL", "true")
	cfg, base := e2eBase(stub)
	cfg.AgentUser = "threads-agent"
	iso, err := newAgentIsolation(cfg, e2eState)
	if err != nil {
		t.Fatal(err)
	}
	folders := e2eFolders(t, cfg.PrincipalsRoot,
		map[string][]string{e2ePrincipal: {"auth.json", "e2e-canary"}},
		map[string]map[string][]byte{e2ePrincipal: {"auth.json": []byte(`{"synthetic":"e2e-login"}`), "e2e-canary": []byte("E2E-RECIPROCAL-CANARY")}})
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{e2ePrincipal: {}}, nil, folders, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	ws, err := newWorkSessions(cfg, e2eState, e2eSigner(t), iso, e2ePrincipals(), credentials, base, e2eVersions(), nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil || ws == nil {
		t.Fatalf("work sessions: %v %v", ws, err)
	}
	return ws, iso, folders, base
}

func runLoop(t *testing.T, ws *hostworker.WorkSessions) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go ws.Run(ctx)
}

// attachAndType attaches a second tmux client, types a line as the writer
// and waits for the program's echo.
func attachAndType(t *testing.T, state string, base []string, key, line string) {
	t.Helper()
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: filepath.Join(state, "tmux"), Env: append(append([]string{}, base...), "HOME="+state)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	att, err := tm.Attach(ctx, key, false, 120, 36)
	if err != nil {
		t.Fatal(err)
	}
	defer att.Close() //nolint:errcheck // test cleanup
	seen := make(chan []byte, 64)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := att.Read(buf)
			if n > 0 {
				seen <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				close(seen)
				return
			}
		}
	}()
	if _, err := att.Write([]byte(line + "\r")); err != nil {
		t.Fatal(err)
	}
	var screen []byte
	deadline := time.After(15 * time.Second)
	for !bytes.Contains(screen, []byte("echo:"+line)) {
		select {
		case b, ok := <-seen:
			if !ok {
				t.Fatalf("attachment closed before the echo of %q", line)
			}
			screen = append(screen, b...)
		case <-deadline:
			t.Fatalf("no echo of %q through the attachment", line)
		}
	}
	var captured []byte
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if captured, err = tm.Capture(ctx, key); err == nil && bytes.Contains(captured, []byte("echo:task-one")) {
			return
		}
	}
	t.Fatalf("capture lacks the start task echo (delivered after the prompt): %v\n%s", err, captured)
}

// TestWorkSessionsE2EIsolatedSession: V1 item 2.
func TestWorkSessionsE2EIsolatedSession(t *testing.T) {
	dir, stub := e2eEnv(t)
	ws, _, folders, base := e2eIsolatedHost(t, stub)
	other := e2eKey("neighbour")
	otherHome := filepath.Join(e2eState, "sessions", other, "home")
	if err := os.MkdirAll(otherHome, 0o700); err != nil {
		t.Fatal(err)
	}
	otherSecret := filepath.Join(otherHome, "secret.txt")
	if err := os.WriteFile(otherSecret, []byte("E2E-FORBIDDEN-neighbour"), 0o600); err != nil {
		t.Fatal(err)
	}
	runLoop(t, ws)
	key := e2eKey("isolated")
	sessionHome := filepath.Join(e2eState, "sessions", key, "home")
	if err := os.MkdirAll(sessionHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionHome, ".e2e-reciprocal-required"), []byte("required"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionHome, ".e2e-neighbour-path"), []byte(otherSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	if reason := e2eStart(ws, key, "task-one"); reason != "" {
		t.Fatalf("start refused: %q", reason)
	}
	report := waitFile(t, filepath.Join(e2eState, "sessions", key, "home", "report.json"))
	attachAndType(t, e2eState, base, key, "hello")
	checkpoint(t, dir, "isolated-running", map[string]any{"key": key, "report": json.RawMessage(report)})
	// Owner decision of 5 Oct 2026: the CLI exits, the same pane continues as
	// a shell of the agent user in the same unit and folder.
	term := e2eTerminal(t, e2eState, base, key)
	term.write(t, "quit\r")
	term.wait(t, "Агент завершился (код 0)")
	waitLive(t, e2eState, base, key, ws1.PhaseShell, true)
	term.write(t, "echo shell-$((6*7)) $(id -un) $PWD; echo $$ > ../home/shell.pid\r")
	term.wait(t, "shell-42 threads-agent "+filepath.Join(e2eState, "sessions", key, "work"))
	shellPID := strings.TrimSpace(string(waitFile(t, filepath.Join(e2eState, "sessions", key, "home", "shell.pid"))))
	term.close()
	checkpoint(t, dir, "isolated-shell", map[string]any{"key": key, "shellPid": shellPID, "report": json.RawMessage(report)})
	if reason := e2eStop(ws, key); reason != "" {
		t.Fatalf("stop failed: %q", reason)
	}
	hb := filepath.Join(e2eState, "sessions", key, "home")
	sizes := func() string {
		var out []string
		for _, name := range []string{"hb-setsid.txt", "hb-daemon.txt"} {
			info, err := os.Stat(filepath.Join(hb, name))
			if err != nil {
				out = append(out, "missing")
				continue
			}
			out = append(out, strconv.FormatInt(info.Size(), 10))
		}
		return strings.Join(out, ",")
	}
	before := sizes()
	time.Sleep(1500 * time.Millisecond)
	// A CLI that exits while its start task waits in the terminal: the task
	// was typed into the CLI's prompt, never read, and must not reach the shell.
	queued := e2eKey("queued")
	queuedHome := filepath.Join(e2eState, "sessions", queued, "home")
	if err := os.MkdirAll(queuedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queuedHome, "exit-unread"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reason := e2eStart(ws, queued, "touch "+filepath.Join(queuedHome, "TASK-RAN")); reason != "" {
		t.Fatalf("queued start refused: %q", reason)
	}
	tm := e2eTmux(t, e2eState, base)
	delivered := false
	for deadline := time.Now().Add(3500 * time.Millisecond); time.Now().Before(deadline) && !delivered; time.Sleep(100 * time.Millisecond) {
		pending, _ := tm.Pending(context.Background())
		_, waiting := pending[queued]
		delivered = !waiting && inPhase(t, tm, queued, ws1.PhaseAgent)
	}
	qterm := e2eTerminal(t, e2eState, base, queued)
	echoed := qterm.has("TASK-RAN")
	waitLive(t, e2eState, base, queued, ws1.PhaseShell, true)
	qterm.write(t, "echo queued-shell-$((6*7))\r")
	qterm.wait(t, "queued-shell-42")
	echoed = echoed || qterm.has("TASK-RAN")
	if _, err := os.Stat(filepath.Join(queuedHome, "TASK-RAN")); !os.IsNotExist(err) {
		t.Fatalf("the shell ran the start task queued for the exited CLI: %v", err)
	}
	qterm.close()
	checkpoint(t, dir, "isolated-queued", map[string]any{"key": queued, "delivered": delivered, "echoed": echoed})
	if reason := e2eStop(ws, queued); reason != "" {
		show, _ := exec.Command("systemctl", "show", "threads-turn-"+queued+".service", "-p", "ActiveState,MainPID,ControlGroup").CombinedOutput()
		proof, _ := exec.Command("sudo", "-n", "/usr/local/lib/threads-agent/launch", "complete", "--turn", queued).CombinedOutput()
		t.Fatalf("queued session stop: %q; unit %s; complete: %s", reason, show, proof)
	}
	_, vaultErr := folders.Version(context.Background(), e2ePrincipal)
	second := e2eKey("second")
	again := e2eStart(ws, second, "task-two")
	if again == "" {
		again = e2eStop(ws, second)
	}
	data := map[string]any{"key": key, "heartbeatFrozen": before == sizes(), "second": second, "secondStart": again}
	if vaultErr != nil {
		data["vaultAfterStop"] = vaultErr.Error()
	}
	checkpoint(t, dir, "isolated-stopped", data)
}

// TestWorkSessionsE2EPersonalUserScope: V1 item 3.
func TestWorkSessionsE2EPersonalUserScope(t *testing.T) {
	dir, stub := e2eEnv(t)
	t.Setenv("HOST_WORK_SESSIONS_REAL", "true")
	cfg, base := e2eBase(stub)
	cfg.PersonalKeyRoot = filepath.Join(os.Getenv("HOME"), "personal-key")
	state := filepath.Join(os.Getenv("HOME"), "personal-state")
	ws, err := newWorkSessions(cfg, state, e2eSigner(t), nil, e2ePrincipals(), ownlogin.New(e2ePrincipal), base, e2eVersions(), nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil || ws == nil {
		t.Fatalf("work sessions: %v %v", ws, err)
	}
	runLoop(t, ws)
	key := e2eKey("personal")
	if reason := e2eStart(ws, key, "task-one"); reason != "" {
		t.Fatalf("start refused: %q", reason)
	}
	// An owner's session runs in the shared work folder with the owner's HOME
	// (the stand-in CLI then reports into that HOME).
	report := waitFile(t, filepath.Join(os.Getenv("HOME"), "report.json"))
	attachAndType(t, state, base, key, "hello")
	checkpoint(t, dir, "personal-running", map[string]any{"key": key, "report": json.RawMessage(report)})
	if reason := e2eStop(ws, key); reason != "" {
		t.Fatalf("stop failed: %q", reason)
	}
	checkpoint(t, dir, "personal-stopped", map[string]any{"key": key})
}

// TestWorkSessionsE2EOwnKeyTurn: V1 item 4, a real isolated turn through the launcher.
func TestWorkSessionsE2EOwnKeyTurn(t *testing.T) {
	dir, stub := e2eEnv(t)
	cfg, _ := e2eBase(stub)
	cfg.AgentUser = "threads-agent"
	iso, err := newAgentIsolation(cfg, e2eState)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "ownkey")
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(keyFile)
	key := strings.TrimSpace(string(raw))
	session := filepath.Join(e2eState, "sessions", e2eKey("ownkey"))
	work, home := filepath.Join(session, "work"), filepath.Join(session, "home")
	for _, d := range []string{work, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CODEX_HOME=" + filepath.Join(home, ".codex"), "CODEX_API_KEY=" + key, "OPENAI_API_KEY=" + key}
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := processRunner{isolation: iso}.Run(context.Background(), ports.Process{
			Argv: []string{stub, "--ownkey"}, Env: env, Dir: work, Stdin: []byte("synthetic-prompt"), Grace: time.Second,
		})
		done <- result{out, err}
	}()
	report := waitFile(t, filepath.Join(home, "ownkey.json"))
	sum := sha256.Sum256([]byte(key))
	own := map[string]any{"keySha256": hex.EncodeToString(sum[:]), "report": json.RawMessage(report)}
	for _, kv := range os.Environ() {
		if strings.Contains(kv, key) {
			own["hostworkerEnvHasKey"] = true
		}
	}
	ps, _ := exec.Command("ps", "-eo", "args").Output()
	own["psHasKey"] = bytes.Contains(ps, []byte(key))
	checkpoint(t, dir, "ownkey-running", own)
	if err := os.WriteFile(filepath.Join(home, "release"), []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || !bytes.Contains(r.out, []byte("ownkey-ok")) || bytes.Contains(r.out, []byte(key)) {
			t.Fatalf("own key turn: %v (output echoes the key: %v)", r.err, bytes.Contains(r.out, []byte(key)))
		}
	case <-time.After(60 * time.Second):
		t.Fatal("own key turn did not finish")
	}
	checkpoint(t, dir, "ownkey-done", map[string]any{"keySha256": own["keySha256"]})
}

// TestWorkSessionsE2EProgramExitingAtStartKeepsTheServerAlive: a program that
// ends at once (a launcher refusal) is a failed start and never takes the
// other sessions of the private tmux server with it (tmux 3.3a crashed).
func TestWorkSessionsE2EProgramExitingAtStartKeepsTheServerAlive(t *testing.T) {
	e2eEnv(t)
	state := filepath.Join(os.Getenv("HOME"), "exit-state")
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: state, Env: []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + state}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	steady := e2eKey("steady")
	t.Cleanup(func() { _ = tm.Stop(ctx, steady) })
	if err := tm.Start(ctx, ports.WorkSessionSpec{Key: steady, Dir: "/", Argv: []string{"/bin/sleep", "300"}, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		key := e2eKey("exits" + strconv.Itoa(i))
		if err := tm.Start(ctx, ports.WorkSessionSpec{Key: key, Dir: "/", Argv: []string{"/usr/bin/false", "x"}, Input: []byte("task"), Cols: 80, Rows: 24}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if err := tm.Deliver(ctx, key); err == nil {
			t.Fatalf("task %d typed into a program that exited", i)
		}
		live, err := tm.List(ctx)
		if err != nil || len(live) != 1 || live[0].Key != steady || !live[0].Alive {
			t.Fatalf("after start %d the server lost its sessions: %+v %v", i, live, err)
		}
	}
}

// e2eScreen is one writing tmux client of a session and what it rendered.
type e2eScreen struct {
	att  ports.TerminalAttachment
	mu   chan struct{}
	text []byte
}

// e2eTerminal attaches a writing client to the session (as the terminal relay does).
func e2eTerminal(t *testing.T, state string, base []string, key string) *e2eScreen {
	t.Helper()
	tm := e2eTmux(t, state, base)
	att, err := tm.Attach(context.Background(), key, false, 120, 36)
	if err != nil {
		t.Fatal(err)
	}
	s := &e2eScreen{att: att, mu: make(chan struct{}, 1)}
	s.mu <- struct{}{}
	go func() {
		buf := make([]byte, 8192)
		for {
			n, err := att.Read(buf)
			<-s.mu
			s.text = append(s.text, buf[:n]...)
			s.mu <- struct{}{}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(s.close)
	return s
}

func (s *e2eScreen) write(t *testing.T, keys string) {
	t.Helper()
	if _, err := s.att.Write([]byte(keys)); err != nil {
		t.Fatal(err)
	}
}

func (s *e2eScreen) has(want string) bool {
	<-s.mu
	defer func() { s.mu <- struct{}{} }()
	return bytes.Contains(s.text, []byte(want))
}

// inPhase reports whether the host now reports the session alive in phase.
func inPhase(t *testing.T, tm *worksession.Tmux, key, phase string) bool {
	t.Helper()
	live, err := tm.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range live {
		if l.Key == key {
			return l.Alive && l.Phase == phase
		}
	}
	return false
}

func (s *e2eScreen) wait(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if s.has(want) {
			return
		}
	}
	t.Fatalf("the terminal never showed %q", want)
}

func (s *e2eScreen) close() { _ = s.att.Close() }

func e2eTmux(t *testing.T, state string, base []string) *worksession.Tmux {
	t.Helper()
	tm, err := worksession.New(worksession.Config{Bin: "tmux", StateDir: filepath.Join(state, "tmux"), Env: append(append([]string{}, base...), "HOME="+state)})
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

// waitLive waits until the host reports the session in phase with alive.
func waitLive(t *testing.T, state string, base []string, key, phase string, alive bool) {
	t.Helper()
	tm := e2eTmux(t, state, base)
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		live, err := tm.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range live {
			if l.Key == key && l.Alive == alive && (phase == "" || l.Phase == phase) {
				return
			}
		}
	}
	t.Fatalf("session %s never reported phase %q alive=%v", key, phase, alive)
}

// e2eJournalReport is what the stand-in CLI saw of its journal directory.
type e2eJournalReport struct {
	Mounted bool   `json:"mounted"`
	Native  string `json:"native"`
	Resumed bool   `json:"resumed"`
	Config  string `json:"config"`
	Path    string `json:"path"`
	// PackagesSeen is true when the session found a Codex update a previous
	// session of its tree made (kept outside the lease).
	PackagesSeen bool `json:"packagesSeen"`
}

// e2eJournal waits for the stand-in's journal report with the wanted resume flag.
func e2eJournal(t *testing.T, home string, resumed bool) e2eJournalReport {
	t.Helper()
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		raw, err := os.ReadFile(filepath.Join(home, "report.json"))
		if err != nil {
			continue
		}
		var report struct {
			Journal e2eJournalReport `json:"journal"`
		}
		if json.Unmarshal(raw, &report) == nil && report.Journal.Mounted && report.Journal.Resumed == resumed {
			return report.Journal
		}
	}
	t.Fatalf("no journal report (resumed=%v) in %s", resumed, home)
	return e2eJournalReport{}
}

// e2eReadJournal reads, as the host worker, the session journal of native id
// in the session journal directory of a session tree once the unit's relay
// opened it to the agent group.
func e2eReadJournal(t *testing.T, ws, native string) (found string, content []byte) {
	t.Helper()
	root := filepath.Join(e2eState, "work-state", "journals", ws, "sessions")
	var lastErr error
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		path, err := worksession.FindJournal("codex", root, native)
		if err != nil {
			lastErr = err
			continue
		}
		raw, err := os.ReadFile(path)
		if err == nil {
			return path, raw
		}
		lastErr = err
	}
	t.Fatalf("the host worker cannot read the journal %s of %s: %v", native, ws, lastErr)
	return "", nil
}

// TestWorkSessionsE2EMainSessionJournal: owner decision of 5 Oct 2026. The
// journal of a session lives in its session tree's journal directory outside
// every lease: the unit binds it over the CLI's journal directory, writes
// there as the agent, the host worker reads it, no other unit or the agent
// user outside its unit reaches it, and a resumed session in a new lease
// continues the same journal (and the CLI's folder trust). A journal larger
// than the lease bounds never blocks the handback or the seal.
func TestWorkSessionsE2EMainSessionJournal(t *testing.T) {
	dir, stub := e2eEnv(t)
	ws, _, folders, _ := e2eIsolatedHost(t, stub)
	runLoop(t, ws)
	first := e2eKey("main")
	home := filepath.Join(e2eState, "sessions", first, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// The person updates Codex inside the session (as with the official installer).
	if err := os.WriteFile(filepath.Join(home, "self-update"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reason := e2eStart(ws, first, ""); reason != "" {
		t.Fatalf("start refused: %q", reason)
	}
	opened := e2eJournal(t, home, false)
	path, raw := e2eReadJournal(t, first, opened.Native)
	// The host records the folder trust before the CLI starts (owner report
	// of 5 Oct 2026): the first session already finds it in its config.
	if !strings.Contains(string(raw), opened.Native) || !strings.Contains(opened.Config, `trust_level = "trusted"`) {
		t.Fatalf("journal %s: %q (config before %q)", path, raw, opened.Config)
	}
	checkpoint(t, dir, "journal-running", map[string]any{"key": first, "path": path})
	if reason := e2eStop(ws, first); reason != "" {
		t.Fatalf("stop after a Codex update in the session (links and a large executable): %q", reason)
	}
	// Another session (the login is leased by one session at a time) sees no
	// session journal: only its own, through its bind.
	neighbour := e2eKey("neighbour")
	if reason := e2eStart(ws, neighbour, ""); reason != "" {
		t.Fatalf("neighbour start refused: %q", reason)
	}
	neighbourReport := waitFile(t, filepath.Join(e2eState, "sessions", neighbour, "home", "report.json"))
	checkpoint(t, dir, "journal-neighbour", map[string]any{"key": neighbour, "neighbour": json.RawMessage(neighbourReport)})
	if reason := e2eStop(ws, neighbour); reason != "" {
		t.Fatalf("neighbour stop: %q", reason)
	}
	if kept, err := os.ReadFile(filepath.Join(e2ePrincipalsRoot(), e2ePrincipal, "config.toml")); err != nil || !strings.Contains(string(kept), "trust_level") {
		t.Fatalf("the CLI's folder trust must stay in the login folder: %q %v", kept, err)
	}
	// A new lease resumes the same native session in the same session tree.
	if err := os.WriteFile(filepath.Join(home, "big-journal"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	resumed := e2eKey("resumed")
	args, _ := json.Marshal(ws1.StartArgs{SessionID: "e2e-" + resumed[:8], Key: resumed, Executor: "codex", Profile: "read", Workspace: first, ResumeNativeID: opened.Native})
	if reason := e2eCommand(ws, ports.HostCommand{PrincipalID: e2ePrincipal, Kind: ws1.CommandStart, Args: args}); reason != "" {
		t.Fatalf("resume refused: %q", reason)
	}
	again := e2eJournal(t, home, true)
	if again.Native != opened.Native || !strings.Contains(again.Config, "trust_level") {
		t.Fatalf("the resumed session continues the native session with its folder trust: %+v", again)
	}
	samePath, grown := e2eReadJournal(t, first, opened.Native)
	if samePath != path || len(grown) <= 8<<20 || !strings.Contains(string(grown), `"resumed": true`) {
		t.Fatalf("one journal grows past the lease bounds: %s %d", samePath, len(grown))
	}
	if !again.PackagesSeen {
		t.Fatal("the Codex update made in the first session was lost with its lease")
	}
	checkpoint(t, dir, "journal-resumed", map[string]any{"key": resumed, "path": path, "size": len(grown), "tree": first, "packagesSeen": again.PackagesSeen})
	if reason := e2eStop(ws, resumed); reason != "" {
		t.Fatalf("a journal over 8 MiB blocked the stop (handback or seal): %q", reason)
	}
	version, err := folders.Version(context.Background(), e2ePrincipal)
	if err != nil || version == "" {
		t.Fatalf("the login stays usable after a long journal: %q %v", version, err)
	}
}

// e2eRealCLI is one pinned official CLI of the smoke (HOSTWORKER_WS_CODEX,
// HOSTWORKER_WS_CLAUDE): its executor, principal, credential file and what
// its first screen without a login shows.
type e2eRealCLI struct {
	executor, principal string
	// files is the logged-out credential home (official auth file names).
	files  map[string]string
	screen *regexp.Regexp
	// absent must not be on the screen: the folder trust question, which
	// the host answers ahead of the CLI (owner report of 5 Oct 2026).
	absent *regexp.Regexp
	// quit is the key that leaves the CLI's first screen.
	quit string
}

// TestWorkSessionsE2ERealCLIs runs the pinned official Codex and Claude CLIs
// through the real launcher (owner decision of 5 Oct 2026): with a logged-out
// credential home and no network neither calls a model. Each interactive
// session lives for more than ten seconds showing the CLI's own first screen,
// exits on Ctrl+C into the shell of the same unit, runs a command there, and
// leaving the shell ends the session.
func TestWorkSessionsE2ERealCLIs(t *testing.T) {
	dir, _ := e2eEnv(t)
	codex, claude := os.Getenv("HOSTWORKER_WS_CODEX"), os.Getenv("HOSTWORKER_WS_CLAUDE")
	if codex == "" || claude == "" {
		t.Skip("needs HOSTWORKER_WS_CODEX and HOSTWORKER_WS_CLAUDE (the pinned official CLIs)")
	}
	t.Setenv("HOST_WORK_SESSIONS_REAL", "true")
	cfg, base := e2eBase(codex)
	cfg.ClaudeBin, cfg.AgentUser = claude, "threads-agent"
	clis := []e2eRealCLI{
		// Codex without a key shows its sign-in onboarding.
		{
			executor: "codex", principal: e2eHost + "-codex", files: map[string]string{"auth.json": `{"auth_mode":"apikey","OPENAI_API_KEY":null}`},
			screen: regexp.MustCompile(`(?i)welcome to codex|sign in with chatgpt|api key`), quit: "\x03",
		},
		// Claude's first onboarding checks api.anthropic.com and exits offline;
		// with onboarding done (as on a host's logged-in principal) it would ask
		// to trust the session folder. The host records that trust in the
		// lease first, so its own main screen shows — no login, no model.
		{
			executor: "claude", principal: e2eHost + "-claude", files: map[string]string{".credentials.json": `{}`, ".claude.json": `{"hasCompletedOnboarding":true,"theme":"dark"}`},
			screen: regexp.MustCompile(`(?i)claude code|/login|api key|\? for shortcuts`), absent: regexp.MustCompile(`(?i)trust this folder|quick safety check|accessing workspace`), quit: "/exit\r",
		},
	}
	principals := make([]ports.PrincipalInfo, 0, len(clis))
	for _, c := range clis {
		principals = append(principals, ports.PrincipalInfo{ID: c.principal, Provider: c.executor, AuthMode: "cli_login", Executors: []string{c.executor}})
	}
	iso, err := newAgentIsolation(cfg, e2eState)
	if err != nil {
		t.Fatal(err)
	}
	layout := map[string][]string{}
	seed := map[string]map[string][]byte{}
	homes := map[string]hostworker.PrincipalHome{}
	for _, c := range clis {
		var names []string
		for name := range c.files {
			if name != ".claude.json" {
				names = append(names, name)
			}
		}
		if _, ok := c.files[".claude.json"]; ok {
			names = append(names, ".claude.json")
		}
		layout[c.principal] = names
		seed[c.principal] = map[string][]byte{}
		for name, content := range c.files {
			seed[c.principal][name] = []byte(content)
		}
		homes[c.principal] = hostworker.PrincipalHome{}
	}
	folders := e2eFolders(t, cfg.PrincipalsRoot, layout, seed)
	credentials := hostworker.NewCredentials(homes, nil, folders, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	ws, err := newWorkSessions(cfg, e2eState, e2eSigner(t), iso, principals, credentials, base, e2eVersions(), nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil || ws == nil {
		t.Fatalf("work sessions: %v %v", ws, err)
	}
	tm := e2eTmux(t, e2eState, base)
	for _, c := range clis {
		key := e2eKey("tui-" + c.executor)
		start := ws1.StartArgs{SessionID: "e2e-" + key[:8], Key: key, Executor: c.executor, Profile: "read"}
		if c.executor == "claude" {
			// Claude reads its instructions from a file the agent user can read.
			start.SystemPrompt = "You are a synthetic smoke agent."
		}
		args, _ := json.Marshal(start)
		if reason := e2eCommand(ws, ports.HostCommand{PrincipalID: c.principal, Kind: ws1.CommandStart, Args: args}); reason != "" {
			t.Fatalf("%s start refused: %q", c.executor, reason)
		}
		started := time.Now()
		term := e2eTerminal(t, e2eState, base, key)
		time.Sleep(12 * time.Second)
		screen, err := tm.Capture(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		plain := ansi.ReplaceAll(screen, nil)
		live, _ := tm.List(context.Background())
		for _, l := range live {
			if l.Key == key && (!l.Alive || l.Phase != ws1.PhaseAgent) {
				t.Fatalf("%s after 12 s: alive=%v phase=%s exit=%v; screen:\n%s", c.executor, l.Alive, l.Phase, l.AgentExitCode, plain)
			}
		}
		waitLive(t, e2eState, base, key, ws1.PhaseAgent, true)
		for _, broken := range []string{"Permission denied (os error 13)", "no complete local package", "Agent exited", "Агент завершился"} {
			if bytes.Contains(plain, []byte(broken)) {
				t.Fatalf("%s did not keep running: %q on screen\n%s", c.executor, broken, plain)
			}
		}
		if !c.screen.Match(plain) {
			t.Fatalf("%s screen after %s shows no CLI interface:\n%s", c.executor, time.Since(started).Round(time.Second), plain)
		}
		if c.absent != nil && c.absent.Match(plain) {
			t.Fatalf("%s still asks to trust its session folder:\n%s", c.executor, plain)
		}
		checkpoint(t, dir, "tui-"+c.executor+"-running", map[string]any{"key": key, "executor": c.executor, "aliveSeconds": int(time.Since(started).Seconds()), "screen": string(plain)})
		// The CLI's own way out (Codex Ctrl+C, Claude /exit: its Ctrl+C needs a
		// second press within a second)
		// until it exits into the shell; the first press may only arm it.
		// The host's report (pane title) tells when the shell has the pane.
		quit := func() {
			for i := 0; i < 6 && !inPhase(t, tm, key, ws1.PhaseShell); i++ {
				term.write(t, c.quit)
				time.Sleep(1500 * time.Millisecond)
			}
			waitLive(t, e2eState, base, key, ws1.PhaseShell, true)
		}
		quit()
		term.wait(t, "Агент завершился")
		term.wait(t, "`agent`")
		term.write(t, "\recho shell-$((6*7)) $(id -un)\r")
		term.wait(t, "shell-42 threads-agent")
		checkpoint(t, dir, "tui-"+c.executor+"-shell", map[string]any{"key": key, "executor": c.executor})
		// `agent` starts the same pinned CLI again through the launcher.
		term.write(t, "agent\r")
		waitLive(t, e2eState, base, key, ws1.PhaseAgent, true)
		time.Sleep(3 * time.Second)
		again, _ := tm.Capture(context.Background(), key)
		if !c.screen.Match(ansi.ReplaceAll(again, nil)) {
			t.Fatalf("%s: `agent` did not show the CLI again:\n%s", c.executor, ansi.ReplaceAll(again, nil))
		}
		quit()
		term.write(t, "\recho again-$((6*7))\r")
		term.wait(t, "again-42")
		term.write(t, "exit\r")
		waitLive(t, e2eState, base, key, "", false)
		term.close()
		if reason := e2eStop(ws, key); reason != "" {
			t.Fatalf("%s stop after the shell ended: %q", c.executor, reason)
		}
		checkpoint(t, dir, "tui-"+c.executor+"-ended", map[string]any{"key": key, "executor": c.executor})
		e2eResumeRealCLI(t, dir, ws, tm, base, c)
	}
}

// e2eFixtureNative is the native session of the recorded journal fixtures.
func e2eFixtureNative(executor string) string {
	if executor == "claude" {
		return "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
	}
	return "01a10bb7-9fe4-7831-9250-9d78d484ed97"
}

// e2eResumeRealCLI resumes a recorded native session with the pinned CLI
// (owner decision of 5 Oct 2026): the journal of a session tree is planted
// in its journal directory, the host starts `codex resume <id>` or
// `claude --resume <id>` in a new lease under the agent user, without a
// login or a model, and the CLI keeps running with its own screen.
func e2eResumeRealCLI(t *testing.T, dir string, ws *hostworker.WorkSessions, tm *worksession.Tmux, _ []string, c e2eRealCLI) {
	t.Helper()
	tree := e2eKey("resume-" + c.executor)
	native := e2eFixtureNative(c.executor)
	fixture, err := os.ReadFile(filepath.Join(os.Getenv("HOSTWORKER_WS_FIXTURES"), map[string]string{"codex": "codex-0.159.2-rollout.jsonl", "claude": "claude-2.1.285-session.jsonl"}[c.executor]))
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(e2eState, "sessions", tree, "work")
	planted := filepath.Join(e2eState, "work-state", "journals", tree, "sessions", "2026", "10", "05", "rollout-2026-10-05T10-59-05-"+native+".jsonl")
	if c.executor == "claude" {
		slug := []byte(work)
		for i, b := range slug {
			if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') {
				slug[i] = '-'
			}
		}
		planted = filepath.Join(e2eState, "work-state", "journals", tree, "projects", string(slug), native+".jsonl")
	}
	if err := os.MkdirAll(filepath.Dir(planted), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planted, []byte(strings.ReplaceAll(string(fixture), "/srv/work", work)), 0o600); err != nil {
		t.Fatal(err)
	}
	// A planted journal is shared with the agent group like one its CLI wrote
	// (the host worker is a member of that group).
	group, err := user.LookupGroup("threads-agent")
	if err != nil {
		t.Fatal(err)
	}
	gid, _ := strconv.Atoi(group.Gid)
	for p := planted; p != filepath.Join(e2eState, "work-state", "journals", tree); p = filepath.Dir(p) {
		mode := os.FileMode(0o2770)
		if p == planted {
			mode = 0o660
		}
		if err := os.Chown(p, -1, gid); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	key := e2eKey("resumed-" + c.executor)
	start := ws1.StartArgs{SessionID: "e2e-" + key[:8], Key: key, Executor: c.executor, Profile: "read", Workspace: tree, ResumeNativeID: native}
	if c.executor == "claude" {
		start.SystemPrompt = "You are a synthetic smoke agent."
	}
	args, _ := json.Marshal(start)
	if reason := e2eCommand(ws, ports.HostCommand{PrincipalID: c.principal, Kind: ws1.CommandStart, Args: args}); reason != "" {
		t.Fatalf("%s resume refused: %q", c.executor, reason)
	}
	started := time.Now()
	time.Sleep(12 * time.Second)
	screen, err := tm.Capture(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	plain := ansi.ReplaceAll(screen, nil)
	live, _ := tm.List(context.Background())
	for _, l := range live {
		if l.Key == key && (!l.Alive || l.Phase != ws1.PhaseAgent) {
			t.Fatalf("%s resume after 12 s: alive=%v phase=%s exit=%v; screen:\n%s", c.executor, l.Alive, l.Phase, l.AgentExitCode, plain)
		}
	}
	checkpoint(t, dir, "tui-"+c.executor+"-resumed", map[string]any{
		"key": key, "executor": c.executor, "native": native, "aliveSeconds": int(time.Since(started).Seconds()), "screen": string(plain),
	})
	if reason := e2eStop(ws, key); reason != "" {
		t.Fatalf("%s resumed stop: %q", c.executor, reason)
	}
}

// ansi strips terminal control sequences from a captured screen.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[\x20-\x2f]*[\x40-\x7e]|\x1b\][^\x07]*\x07|\x1b[()][A-Za-z0-9]`)
