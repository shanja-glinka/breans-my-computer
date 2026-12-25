package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// turnName is the shape of a launcher unit id: 32 lower-case hex characters.
var turnName = regexp.MustCompile("^[0-9a-f]{32}$")

// systemFakeRunner resolves an executable to itself; the tests never start a process.
type systemFakeRunner struct{}

func (systemFakeRunner) Resolve(executable string) (ports.Binary, error) {
	return ports.Binary{Path: executable, Digest: "checked"}, nil
}

func (systemFakeRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return nil, errors.New("not used")
}

func (systemFakeRunner) Start(context.Context, ports.Process) (ports.Session, error) {
	return nil, errors.New("not used")
}

func TestSystemRoutesFollowRegistrationAfterColdStart(t *testing.T) {
	t.Parallel()
	startup := map[string]string{"codex": "unavailable", "claude": "ok old", "unsupported": "blocked: version"}
	ready := make(chan struct{})
	current := map[string]string{"codex": "0.177.3"}
	read := func() map[string]string { return current }
	if got := registeredRoutes(startup, ready, read); got != nil {
		t.Fatalf("premature readiness: %v", got)
	}
	close(ready)
	got := registeredRoutes(startup, ready, read)
	if got["codex"] != "ok 0.177.3" || got["claude"] != "unavailable" || got["unsupported"] != "blocked: version" {
		t.Fatalf("stale startup routes: %v", got)
	}
	current = map[string]string{"claude": "2.1.337"}
	next := registeredRoutes(startup, ready, read)
	if next["codex"] != "unavailable" || next["claude"] != "ok 2.1.337" || got["codex"] != "ok 0.177.3" {
		t.Fatalf("stale re-registration: first %v, next %v", got, next)
	}
}

// systemFakeProbe reports a Codex CLI of the range the live sessions serve.
type systemFakeProbe struct{}

func (systemFakeProbe) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{BinaryDigest: "checked", Executor: clisupport.Codex, CLIVersion: clisupport.CodexFrom}, nil
}

func (systemFakeProbe) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, errors.New("not used")
}

// systemFakeBind stands in for the launcher's login bind: it records the order of the calls and makes the CLI folder the
// launcher would make, so a test sees what the server builder asks for.
type systemFakeBind struct {
	verifyErr error
	calls     []string
	cli       string
	trusted   []string
}

func (b *systemFakeBind) VerifyLogin(_ context.Context, principal string) error {
	b.calls = append(b.calls, "verify "+principal)
	return b.verifyErr
}

func (b *systemFakeBind) PrepareCLIFolder(_ context.Context, principal, executor, path string, trusted []string) error {
	b.calls = append(b.calls, "prepare "+principal+" "+executor)
	b.cli, b.trusted = path, trusted
	return os.MkdirAll(path, 0o700)
}

func (b *systemFakeBind) CleanupRoot(context.Context, string, string) error { return nil }

// systemTestSessions makes the session tree of a test host and the isolation launcher that shares it.
func systemTestSessions(t *testing.T) (string, *agentlauncher.Launcher) {
	t.Helper()
	sessions := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	iso := agentlauncher.New(agentlauncher.Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: sessions})
	return sessions, iso
}

// systemTestConfig is the loop configuration of a test system host with a Codex CLI.
func systemTestConfig(t *testing.T, bind hostworker.LoginBinder) (cfg hostworker.AssistantLoopsConfig, sessions string) {
	t.Helper()
	sessions, iso := systemTestSessions(t)
	probes := map[string]ports.CLIExecutor{clisupport.Codex: systemFakeProbe{}}
	cfg, err := systemAssistantConfig(systemCLIs{codex: "/opt/codex/bin/codex"}, probes, systemFakeRunner{}, iso, bind,
		filepath.Join(filepath.Dir(sessions), "assistant-system"), sessions, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, sessions
}

func envValue(env []string, name string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v
		}
	}
	return ""
}

// The system loop runs only where every condition holds: a host without a personal key root, not the fake, and isolated
// processes (IMPL-083 F01). Any other host keeps the personal rule, which builds nothing on a system host.
func TestSystemLoopNeedsEveryCondition(t *testing.T) {
	on := config.HostWorkerConfig{}
	personal := on
	personal.PersonalKeyRoot = "/var/lib/threads/personal"
	fake := on
	fake.Fake = true
	cases := []struct {
		name     string
		cfg      config.HostWorkerConfig
		isolated bool
		want     bool
	}{
		{"isolated system host", on, true, true},
		{"no isolation", on, false, false},
		{"personal computer", personal, true, false},
		{"fake host", fake, true, false},
	}
	for _, tc := range cases {
		if got := systemLoopOn(tc.cfg, tc.isolated); got != tc.want {
			t.Errorf("%s: systemLoopOn = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The server of a principal runs with that principal's login bound in and with nothing of the host's login: its environment is an
// allow-list of its own, and its home, CLI folder and journal lie in its own session tree, shared with the agent group (IMPL-083 F01).
func TestSystemLoopServerBindsItsOwnPrincipal(t *testing.T) {
	t.Setenv("CODEX_HOME", "/host/owner/.codex")
	t.Setenv("USER", "hostowner")
	t.Setenv("HOME", "/host/owner")
	bind := &systemFakeBind{}
	cfg, sessions := systemTestConfig(t, bind)
	spec, _, err := cfg.SessionServer(t.Context(), "principal-A", "session-A")
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	if spec.Principal != "principal-A" || spec.LoginBind != "codex" || len(spec.Journals) != 1 {
		t.Fatalf("spec = %+v", spec)
	}
	tree := systemServerTree(sessions, "principal-A", "session-A")
	if !slices.Equal(spec.Journals, []string{filepath.Join(tree, "journal", "sessions")}) {
		t.Fatalf("journals = %v, want the rollouts of the server's own tree", spec.Journals)
	}
	// The CLI folder is the folder of the run's own turn: the launcher refuses any other (provision.sh prepare_login_bind).
	if !turnName.MatchString(spec.LauncherTurn) || bind.cli != filepath.Join(tree, "attempts", spec.LauncherTurn, "cli") {
		t.Fatalf("launcher turn %q does not name the CLI folder %q", spec.LauncherTurn, bind.cli)
	}
	for _, p := range append([]string{spec.Dir}, spec.Journals...) {
		if !strings.HasPrefix(p, sessions+string(filepath.Separator)) {
			t.Fatalf("%s lies outside the session tree %s", p, sessions)
		}
	}
	for _, kv := range spec.Env {
		name, _, _ := strings.Cut(kv, "=")
		if name != "LANG" && name != "HOME" && name != "CODEX_HOME" {
			t.Fatalf("environment entry %q is not on the allow-list", kv)
		}
	}
	if envValue(spec.Env, "HOME") != spec.Dir || !strings.HasPrefix(envValue(spec.Env, "CODEX_HOME"), sessions+string(filepath.Separator)) {
		t.Fatalf("HOME and CODEX_HOME must be the server's own folders: %v", spec.Env)
	}
	if strings.Contains(strings.Join(spec.Env, " "), "host/owner") || strings.Contains(strings.Join(spec.Env, " "), "hostowner") {
		t.Fatalf("the host's login reaches the process: %v", spec.Env)
	}
	if want := []string{"verify principal-A", "prepare principal-A codex"}; !slices.Equal(bind.calls, want) {
		t.Fatalf("login calls = %v, want %v", bind.calls, want)
	}
	if bind.cli != envValue(spec.Env, "CODEX_HOME") || !slices.Equal(bind.trusted, []string{spec.Dir}) {
		t.Fatalf("CLI folder %q trusted %v do not match the environment", bind.cli, bind.trusted)
	}
	info, err := os.Stat(spec.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o070 != 0o070 {
		t.Fatalf("home mode %v is not shared with the agent group", info.Mode())
	}
	// Another principal gets a tree of its own: no folder of one principal is the other's.
	other, _, err := cfg.SessionServer(t.Context(), "principal-B", "session-A")
	if err != nil {
		t.Fatalf("second server: %v", err)
	}
	if other.Dir == spec.Dir || filepath.Dir(other.Dir) == filepath.Dir(spec.Dir) {
		t.Fatalf("principals share a session tree: %s and %s", spec.Dir, other.Dir)
	}
	// Another session of the same principal gets a tree of its own too: its unit reads none of this session's threads (IMPL-083 F01).
	sibling, _, err := cfg.SessionServer(t.Context(), "principal-A", "session-B")
	if err != nil {
		t.Fatalf("sibling server: %v", err)
	}
	if sibling.Dir == spec.Dir || filepath.Dir(sibling.Dir) == filepath.Dir(spec.Dir) {
		t.Fatalf("sessions of one principal share a session tree: %s and %s", spec.Dir, sibling.Dir)
	}
}

// A login the store refuses starts nothing: no CLI folder is made and no session tree is written (IMPL-083 F01).
func TestSystemLoopServerRefusesAnUnverifiedLogin(t *testing.T) {
	bind := &systemFakeBind{verifyErr: errors.New("shared login belongs to another account")}
	cfg, sessions := systemTestConfig(t, bind)
	if _, _, err := cfg.SessionServer(t.Context(), "principal-A", "session-1"); err == nil {
		t.Fatal("a refused login starts a server")
	}
	if !slices.Equal(bind.calls, []string{"verify principal-A"}) {
		t.Fatalf("calls after a refused login = %v", bind.calls)
	}
	if entries, err := os.ReadDir(sessions); err != nil || len(entries) != 0 {
		t.Fatalf("session tree written after a refused login: %v %v", entries, err)
	}
}

// A thread runs in a directory of its own session tree, shared with the agent group before its thread starts (IMPL-083 F01).
func TestSystemLoopThreadDirectoryIsItsOwnShare(t *testing.T) {
	cfg, sessions := systemTestConfig(t, &systemFakeBind{})
	treeOne, treeTwo := systemServerTree(sessions, "principal-A", "session-1"), systemServerTree(sessions, "principal-A", "session-2")
	dir, other := cfg.WorkDir("principal-A", "session-1"), cfg.WorkDir("principal-A", "session-2")
	if filepath.Dir(dir) != filepath.Join(treeOne, "loop-cwd") || filepath.Dir(other) != filepath.Join(treeTwo, "loop-cwd") ||
		treeOne == treeTwo || filepath.Dir(treeOne) != sessions || dir == other {
		t.Fatalf("thread directories %s and %s are not each in the server tree of its own session (%s, %s)", dir, other, treeOne, treeTwo)
	}
	if cfg.WorkDir("principal-B", "session-1") == dir {
		t.Fatalf("two principals share the thread directory %s", dir)
	}
	for _, d := range []string{dir, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := cfg.PrepareWorkDir(d); err != nil {
			t.Fatalf("prepare %s: %v", d, err)
		}
		info, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o050 != 0o050 {
			t.Fatalf("thread directory mode %v is not readable by the agent group", info.Mode())
		}
	}
}

// Without Codex nothing is built; with Codex but without the isolation or the login bind the sessions are refused; with both the host
// enforces the write barrier for Codex alone, so a protected input (every input of a live session since IMPL-084) reaches it (IMPL-083
// F01; regression 11.12: a shared host without the fence refused every personal chat paid by the platform).
func TestSystemLoopNeedsCodexIsolationAndBind(t *testing.T) {
	sessions, iso := systemTestSessions(t)
	bind := &systemFakeBind{}
	probes := map[string]ports.CLIExecutor{clisupport.Codex: systemFakeProbe{}}
	root := filepath.Join(filepath.Dir(sessions), "assistant-system")
	if loops, err := newSystemAssistantLoops(systemCLIs{codex: ""}, probes, systemFakeRunner{}, iso, bind, root, sessions, nil, nil, nil, nil); loops != nil || err != nil {
		t.Fatalf("no Codex: loops %v, err %v", loops, err)
	}
	if _, err := newSystemAssistantLoops(systemCLIs{codex: "/opt/codex/bin/codex"}, probes, systemFakeRunner{}, nil, bind, root, sessions, nil, nil, nil, nil); err == nil {
		t.Fatal("sessions without the isolation are refused")
	}
	if _, err := newSystemAssistantLoops(systemCLIs{codex: "/opt/codex/bin/codex"}, probes, systemFakeRunner{}, iso, nil, root, sessions, nil, nil, nil, nil); err == nil {
		t.Fatal("sessions without the login bind are refused")
	}
	// The barrier route is the host's own Orchestrator link.
	loops, err := newSystemAssistantLoops(systemCLIs{codex: "/opt/codex/bin/codex"}, probes, systemFakeRunner{}, iso, bind, root, sessions, hostclient.LoopClient{}, nil, nil, nil)
	if err != nil || loops == nil {
		t.Fatalf("system sessions: loops %v, err %v", loops, err)
	}
	if !loops.SupportsWriteFence(clisupport.Codex) {
		t.Fatal("a system host does not enforce the write barrier for Codex")
	}
	if loops.SupportsWriteFence(clisupport.Claude) {
		t.Fatal("a system host announces a write fence for Claude, which it does not run")
	}
}

// A system host configured for Codex alone serves only Codex: Serves names the executor it runs and nothing else, and a host without assistant sessions serves
// none, so the loop is announced for Codex and never for Claude on this host (IMPL-083 F01).
func TestSystemLoopServesCodexOnly(t *testing.T) {
	sessions, iso := systemTestSessions(t)
	root := filepath.Join(filepath.Dir(sessions), "assistant-system")
	probes := map[string]ports.CLIExecutor{clisupport.Codex: systemFakeProbe{}}
	loops, err := newSystemAssistantLoops(systemCLIs{codex: "/opt/codex/bin/codex"}, probes, systemFakeRunner{}, iso, &systemFakeBind{}, root, sessions, nil, nil, nil, nil)
	if err != nil || loops == nil {
		t.Fatalf("system sessions: loops %v, err %v", loops, err)
	}
	if !loops.Serves(clisupport.Codex) {
		t.Fatal("the system host does not serve Codex")
	}
	if loops.Serves(clisupport.Claude) {
		t.Fatal("the system host serves Claude, which it does not isolate")
	}
	var none *hostworker.AssistantLoops
	if none.Serves(clisupport.Codex) {
		t.Fatal("a host without assistant sessions serves Codex")
	}
}

type systemClaudeBind struct {
	systemFakeBind
	tracked bool
}

func (b *systemClaudeBind) SeedClaudeCopy(_ context.Context, principal, root, cli string, margin time.Duration, track bool) (func(), error) {
	if principal != "viena-claude" || cli != b.cli || !strings.HasPrefix(cli, root+"/attempts/") || !track || margin < hostworker.ClaudeSelfRefreshWindow {
		return nil, errors.New("wrong session credential")
	}
	b.tracked = true
	return func() { b.tracked = false }, nil
}

func (*systemClaudeBind) Version(context.Context, string) (string, error) { return "login-1", nil }

type systemClaudeProbe struct{ systemFakeProbe }

func (systemClaudeProbe) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{BinaryDigest: "checked", Executor: clisupport.Claude, CLIVersion: clisupport.ClaudeChecked}, nil
}

func TestSystemClaudeHasBoundProfilePerSession(t *testing.T) {
	sessions, iso := systemTestSessions(t)
	bind := &systemClaudeBind{}
	bins := systemCLIs{claude: "/opt/claude"}
	probes := map[string]ports.CLIExecutor{clisupport.Claude: systemClaudeProbe{}}
	cfg, err := systemAssistantConfig(bins, probes, systemFakeRunner{}, iso, bind, t.TempDir(), sessions, hostclient.LoopClient{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	loops := hostworker.NewAssistantLoops(cfg)
	if !loops.Serves("claude") || loops.SupportsWriteFence("claude") != (runtime.GOOS == "linux") || loops.Serves("codex") {
		t.Fatal("wrong providers")
	}
	spec, release, err := cfg.Backends["claude"].SessionServer(t.Context(), "viena-claude", "test")
	if err != nil {
		t.Fatal(err)
	}
	cwd := cfg.WorkDir(spec.Principal, "test")
	root := filepath.Dir(cwd)
	if !bind.tracked || spec.LoginBind != "claude" || envValue(spec.Env, "CLAUDE_CONFIG_DIR") != bind.cli || envValue(spec.Env, "HOME") != filepath.Join(root, "home") || bind.cli != filepath.Join(root, "attempts", spec.LauncherTurn, "cli") || !slices.Equal(spec.Journals, []string{filepath.Join(root, "journal", "projects")}) {
		t.Fatal("incorrect login bind")
	}
	profile := spec.Settings[len(spec.Settings)-1]
	if info, err := os.Stat(profile); err != nil || info.Mode().Perm()&0o070 != 0 {
		t.Fatalf("profile must stay private until the thread is prepared: %v, %v", info, err)
	}
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cfg.PrepareWorkDir(cwd); err != nil {
		t.Fatal(err)
	}
	for path, bits := range map[string]os.FileMode{
		cwd: 0o050, spec.Dir: 0o050, profile: 0o040,
		filepath.Join(root, "home"): 0o070, spec.Journals[0]: 0o070,
	} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm()&bits != bits {
			t.Fatalf("missing group permissions %o on %s: %v, %v", bits, path, info, err)
		}
	}
	if err := release(); err != nil || bind.tracked {
		t.Fatal("copy retained after release")
	}
}

type digestRunner struct{ systemFakeRunner }

func (digestRunner) Resolve(path string) (ports.Binary, error) {
	return ports.Binary{Path: path, Digest: "verified"}, nil
}

func TestSystemCodexReusesOnlyVerifiedVersion(t *testing.T) {
	caps := ports.Capabilities{Executor: "codex", CLIVersion: clisupport.CodexChecked, BinaryDigest: "verified"}
	bins := systemCLIs{codex: "/opt/codex", verified: map[string]ports.Capabilities{"codex": caps}}
	if _, err := bins.binary(t.Context(), "codex", digestRunner{}, nil); err != nil {
		t.Fatal(err)
	}
	caps.BinaryDigest = "different"
	bins.verified["codex"] = caps
	if _, err := bins.binary(t.Context(), "codex", digestRunner{}, nil); err == nil {
		t.Fatal("changed CLI passed without a probe")
	}
}

func TestChangedCLIRejectsProbeOfDifferentFile(t *testing.T) {
	bins := systemCLIs{codex: "/opt/codex"}
	if _, err := bins.binary(t.Context(), "codex", digestRunner{}, systemFakeProbe{}); err == nil {
		t.Fatal("probe of another binary passed")
	}
}
