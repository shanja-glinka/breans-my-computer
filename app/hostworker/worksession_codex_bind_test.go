package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// workBindFolders is a shared host's login store with the login bind, for work sessions: it
// records the seeds, the trust records of the old form and the substitution checks.
type workBindFolders struct {
	mu       sync.Mutex
	home     string
	version  string
	verdicts []error
	checks   int
	cleared  []string
	seeded   []workSeed
}

type workSeed struct {
	principal, executor, path string
	trusted                   []string
}

type workVerdict struct{ substituted bool }

func (v workVerdict) Error() string     { return "verdict" }
func (v workVerdict) Substituted() bool { return v.substituted }

func (f *workBindFolders) Principals() []string { return nil }

func (f *workBindFolders) Home(context.Context, string) (string, error) {
	return f.home, nil
}

func (f *workBindFolders) Version(context.Context, string) (string, error) { return f.version, nil }

func (f *workBindFolders) NewCandidate(context.Context, string) (home, version string, err error) {
	return "", "", errors.New("no candidate")
}

func (f *workBindFolders) Activate(context.Context, string, string) (bool, error) {
	return false, errors.New("no activation")
}

func (f *workBindFolders) Discard(context.Context, string, string) error { return nil }
func (f *workBindFolders) Share(context.Context, string) (func(), error) { return func() {}, nil }
func (f *workBindFolders) Hold(context.Context, string, []string) error  { return nil }

func (f *workBindFolders) Held(context.Context, string) (turns []string, held bool, err error) {
	return nil, false, nil
}

func (f *workBindFolders) ClearHold(context.Context, string, []string) error { return nil }

func (f *workBindFolders) CheckCredential(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if len(f.verdicts) == 0 {
		return nil
	}
	err := f.verdicts[0]
	f.verdicts = f.verdicts[1:]
	return err
}

func (f *workBindFolders) ClearLogin(_ context.Context, principal, _, _ string) (bool, error) {
	f.mu.Lock()
	f.cleared = append(f.cleared, principal)
	f.mu.Unlock()
	return true, nil
}

func (f *workBindFolders) SeedCLIFolder(_ context.Context, principal, executor, path string, trusted []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := os.Stat(path); err != nil {
		return errors.New("the launcher must have made the CLI folder before the seed")
	}
	f.seeded = append(f.seeded, workSeed{principal, executor, path, trusted})
	return nil
}

// workBinding is the root launcher's CLI folder verb: it makes the folder.
type workBinding struct {
	mu      sync.Mutex
	folders []string
}

func (b *workBinding) CLIFolder(_ context.Context, _, path string) error {
	b.mu.Lock()
	b.folders = append(b.folders, path)
	b.mu.Unlock()
	return os.MkdirAll(path, 0o700)
}

func (b *workBinding) LoginStoreMigrate(context.Context, string) error   { return nil }
func (b *workBinding) CleanupRoot(context.Context, string, string) error { return nil }

// workJournals names the journal directory of each executor, as the real journals do.
type workJournals struct{ ports.SessionJournals }

func (workJournals) Dir(executor string) string {
	if executor == executorClaude {
		return "projects"
	}
	return "sessions"
}

type claudeLauncher struct{}

func (claudeLauncher) Launch(ws1.StartArgs, string, string, string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/claude"}, CredentialHomeEnv: "CLAUDE_CONFIG_DIR"}, nil
}

func (claudeLauncher) PrivateFiles(string) []string { return nil }

const workBindKey = "a1b2c3d4e5f6a7b8"

func workBindManager(t *testing.T, launcher ports.InteractiveLauncher, folders *workBindFolders, binding *workBinding, principal ports.PrincipalInfo) (*WorkSessions, *specRuntime, string) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	credentials := NewCredentials(map[string]PrincipalHome{principal.ID: {}}, nil, folders, log).WithVerifyPause(time.Millisecond)
	if binding != nil {
		credentials.WithLoginBinding(binding)
	}
	runtime, root := &specRuntime{}, t.TempDir()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: launcher, Link: nilLink{}, Root: root, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{principal}, Credentials: credentials, Journals: workJournals{},
	}, log)
	if err != nil {
		t.Fatal(err)
	}
	return m, runtime, root
}

// IMPL-059 B2b: a Codex work session on a shared host runs in its own session home with the CLI
// folder <home>/.codex that the root launcher makes and the host seeds with the trust record of
// the session's work folder; the principal's folder is never its HOME or CODEX_HOME; the journal,
// the packages and .local are the kept directories of the launcher call; and the session asks for
// the login bind.
func TestCodexWorkSessionRunsInItsOwnHomeWithAKeptCLIFolderAndABoundLogin(t *testing.T) {
	t.Parallel()
	const principalFolder = "/fake/principals/h-codex"
	folders, binding := &workBindFolders{home: principalFolder, version: "v1"}, &workBinding{}
	m, runtime, root := workBindManager(t, codexLauncher{}, folders, binding, ports.PrincipalInfo{ID: "h-codex", AuthMode: "cli_login", Executors: []string{"codex"}})
	args := ws1.StartArgs{SessionID: "s", Key: workBindKey, Executor: "codex", Task: "t", Profile: orch.WorkProfileRead}
	if reason := m.start(t.Context(), "h-codex", args); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	home := filepath.Join(root, "sessions", workBindKey, "home")
	cli := filepath.Join(home, ".codex")
	spec := runtime.spec
	if spec.LoginBind != "codex" || spec.Principal != "h-codex" || spec.Dir != filepath.Join(root, "sessions", workBindKey, "work") {
		t.Fatalf("spec %+v", spec)
	}
	if !slices.Contains(spec.Env, "HOME="+home) || !slices.Contains(spec.Env, "CODEX_HOME="+cli) {
		t.Fatalf("env %v; want the session home and its CLI folder", spec.Env)
	}
	for _, kv := range spec.Env {
		if kv == "HOME="+principalFolder || kv == "CODEX_HOME="+principalFolder {
			t.Fatalf("the principal's folder became a home: %v", spec.Env)
		}
	}
	journals := filepath.Join(root, "work-state", "journals", workBindKey)
	if want := []string{filepath.Join(journals, "sessions"), filepath.Join(journals, "packages"), filepath.Join(journals, ".local")}; !slices.Equal(spec.Kept, want) {
		t.Fatalf("kept %v, want %v", spec.Kept, want)
	}
	if !slices.Equal(binding.folders, []string{cli}) {
		t.Fatalf("CLI folders made %v", binding.folders)
	}
	if len(folders.seeded) != 1 {
		t.Fatalf("seeds %+v; want exactly one", folders.seeded)
	}
	if folders.seeded[0].path != cli || folders.seeded[0].executor != "codex" || !slices.Equal(folders.seeded[0].trusted, []string{spec.Dir}) {
		t.Fatalf("seed %+v", folders.seeded[0])
	}
	if folders.checks != 1 {
		t.Fatalf("substitution checks %d", folders.checks)
	}
	if _, err := os.Stat(filepath.Join(home, "tmp")); err == nil {
		t.Fatal("the old mount points were made in the session home")
	}
	if k := m.key(workBindKey); k == nil || k.Principal != "h-codex" {
		t.Fatalf("session state %+v", k)
	}
}

// A Codex session is refused before anything starts when its login belongs to another account
// (the principal is then set to "not signed in"), when it has none, or when the host has no login bind.
func TestCodexWorkSessionIsRefusedWithoutAUsableBoundLogin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		folders *workBindFolders
		bound   bool
		reason  string
		cleared int
	}{
		{name: "substituted", folders: &workBindFolders{version: "v1", verdicts: []error{workVerdict{true}, workVerdict{true}}}, bound: true, reason: "credential_missing", cleared: 1},
		{name: "no login", folders: &workBindFolders{version: ""}, bound: true, reason: "credential_missing"},
		{name: "no login bind", folders: &workBindFolders{version: "v1"}, bound: false, reason: "credential_home_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var binding *workBinding
			if tc.bound {
				binding = &workBinding{}
			}
			m, runtime, _ := workBindManager(t, codexLauncher{}, tc.folders, binding, ports.PrincipalInfo{ID: "h-codex", AuthMode: "cli_login", Executors: []string{"codex"}})
			args := ws1.StartArgs{SessionID: "s", Key: workBindKey, Executor: "codex", Profile: orch.WorkProfileRead}
			if got := m.start(t.Context(), "h-codex", args); got != tc.reason {
				t.Fatalf("start = %q, want %q", got, tc.reason)
			}
			if runtime.spec.Key != "" || len(tc.folders.cleared) != tc.cleared || len(tc.folders.seeded) != 0 {
				t.Fatalf("started %q, cleared %v, seeded %v", runtime.spec.Key, tc.folders.cleared, tc.folders.seeded)
			}
			if binding != nil && len(binding.folders) != 0 {
				t.Fatalf("a refused session got a CLI folder: %v", binding.folders)
			}
		})
	}
}

// claudeBindManager is workBindManager for a Claude principal whose host-held login expires in
// expiresMin minutes; it returns the fake credential-sync too.
func claudeBindManager(t *testing.T, folders *workBindFolders, expiresMin int) (*WorkSessions, *specRuntime, *fakeSync, *ClaudeCopies, string) {
	t.Helper()
	m, runtime, root := workBindManager(t, claudeLauncher{}, folders, &workBinding{}, ports.PrincipalInfo{ID: "h-claude", AuthMode: "cli_login", Executors: []string{"claude"}})
	syncer := &fakeSync{}
	copies := &ClaudeCopies{Sync: syncer, Login: &memLogin{file: loginFile(t, expiresMin)}, Now: func() time.Time { return time.UnixMilli(clock) }}
	m.cfg.Credentials.(*Credentials).WithClaudeCopies(copies)
	return m, runtime, syncer, copies, root
}

// IMPL-059 B2b-2: a Claude work session runs in its own home with the CLI folder <home>/.claude,
// seeded by the launcher-made folder and the host's copy of the login without the refresh token;
// the principal's folder is never its HOME or CLAUDE_CONFIG_DIR; no trust record is written into
// it; the copy is kept current while the session lives and stops being tracked at its stop.
func TestClaudeWorkSessionRunsInItsOwnHomeWithACopyOfTheLogin(t *testing.T) {
	t.Parallel()
	const principalFolder = "/fake/principals/h-claude"
	folders := &workBindFolders{home: principalFolder, version: "v1"}
	m, runtime, syncer, copies, root := claudeBindManager(t, folders, 120)
	args := ws1.StartArgs{SessionID: "s", Key: workBindKey, Executor: "claude", Profile: orch.WorkProfileRead}
	if reason := m.start(t.Context(), "h-claude", args); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	home := filepath.Join(root, "sessions", workBindKey, "home")
	cli := filepath.Join(home, ".claude")
	spec := runtime.spec
	if spec.LoginBind != "claude" || spec.Principal != "h-claude" {
		t.Fatalf("spec %+v", spec)
	}
	if !slices.Contains(spec.Env, "HOME="+home) || !slices.Contains(spec.Env, "CLAUDE_CONFIG_DIR="+cli) {
		t.Fatalf("env %v; want the session home and its CLI folder", spec.Env)
	}
	if want := []string{filepath.Join(root, "work-state", "journals", workBindKey, "projects")}; !slices.Equal(spec.Kept, want) {
		t.Fatalf("kept %v, want %v", spec.Kept, want)
	}
	if len(folders.seeded) != 1 || folders.seeded[0].executor != "claude" || folders.seeded[0].path != cli || !slices.Equal(folders.seeded[0].trusted, []string{spec.Dir}) {
		t.Fatalf("seeds %+v", folders.seeded)
	}
	if len(syncer.calls) != 1 || !strings.HasPrefix(syncer.calls[0], filepath.Join(root, "sessions", workBindKey)+"|"+cli+"|h-claude|") || strings.Contains(syncer.calls[0], "refreshToken") || strings.Contains(syncer.calls[0], "ref-old") {
		t.Fatalf("copy writes %v; want one without a refresh token", syncer.calls)
	}
	if copies.Live("h-claude") != 1 {
		t.Fatalf("live copies %d, want 1", copies.Live("h-claude"))
	}
	// The stop of a session ends in forget, which ends the registration.
	m.forget(workBindKey)
	if copies.Live("h-claude") != 0 {
		t.Fatalf("live copies after the stop: %d", copies.Live("h-claude"))
	}
}

// A Claude work session is refused when the host-held access token is too short, when the
// principal has no login, and when the host has no copy writer; nothing starts, nothing is tracked.
func TestClaudeWorkSessionIsRefusedWithoutAUsableCopy(t *testing.T) {
	t.Parallel()
	short := &workBindFolders{version: "v1"}
	m, runtime, syncer, copies, _ := claudeBindManager(t, short, 5)
	args := ws1.StartArgs{SessionID: "s", Key: workBindKey, Executor: "claude", Profile: orch.WorkProfileRead}
	if got := m.start(t.Context(), "h-claude", args); got != "credential_token_short" || runtime.spec.Key != "" || len(syncer.calls) != 0 || copies.Live("h-claude") != 0 {
		t.Fatalf("short token: %q started %q writes %v", got, runtime.spec.Key, syncer.calls)
	}
	none := &workBindFolders{version: ""}
	m, runtime, _, _, _ = claudeBindManager(t, none, 120)
	if got := m.start(t.Context(), "h-claude", args); got != "credential_missing" || runtime.spec.Key != "" {
		t.Fatalf("no login: %q", got)
	}
	bare := &workBindFolders{version: "v1"}
	m, runtime, _ = workBindManager(t, claudeLauncher{}, bare, &workBinding{}, ports.PrincipalInfo{ID: "h-claude", AuthMode: "cli_login", Executors: []string{"claude"}})
	if got := m.start(t.Context(), "h-claude", args); got != "credential_home_unavailable" || runtime.spec.Key != "" {
		t.Fatalf("no copy writer: %q", got)
	}
}

// A host that restarts finds its Claude sessions running: their copies are registered again and
// the next refresh cycle writes them.
func TestRestartedHostRegistersTheClaudeSessionsItFinds(t *testing.T) {
	t.Parallel()
	m, _, syncer, copies, root := claudeBindManager(t, &workBindFolders{version: "v1"}, 120)
	m.keys[workBindKey] = &keyState{Key: workBindKey, Workspace: workBindKey, Executor: "claude", Principal: "h-claude"}
	m.adoptClaudeSessions()
	if copies.Live("h-claude") != 1 || len(syncer.calls) != 0 {
		t.Fatalf("live %d writes %v", copies.Live("h-claude"), syncer.calls)
	}
	copies.Rewrite(t.Context(), "h-claude")
	if len(syncer.calls) != 1 || !strings.HasPrefix(syncer.calls[0], filepath.Join(root, "sessions", workBindKey)+"|") {
		t.Fatalf("writes %v", syncer.calls)
	}
	m.forget(workBindKey)
	if copies.Live("h-claude") != 0 {
		t.Fatal("a forgotten session stays registered")
	}
}
