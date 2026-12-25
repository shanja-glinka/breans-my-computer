package hostworker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// shellSource is the work core of the test: one folder and a generation a test moves.
type shellSource struct {
	mu         sync.Mutex
	path, mode string
	generation int64
	// onRead runs after the nth read, to move the folder between the host's two readings.
	onRead func(n int)
	reads  int
	// asked is every id the host resolved the folder by.
	asked []string
}

func (s *shellSource) Workspace(_ context.Context, containerID string) (WorkspaceRef, error) {
	s.mu.Lock()
	ref := WorkspaceRef{RealPath: s.path, Mode: s.mode, Generation: s.generation}
	s.asked = append(s.asked, containerID)
	s.reads++
	n, hook := s.reads, s.onRead
	s.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return ref, nil
}

func (s *shellSource) rebind() {
	s.mu.Lock()
	s.generation++
	s.mu.Unlock()
}

// shellRuntime records the pane's start and stops.
type shellRuntime struct {
	specRuntime
	mu      sync.Mutex
	started []ports.WorkSessionSpec
	stopped []string
}

func (r *shellRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = append(r.started, s)
	return nil
}

func (r *shellRuntime) Stop(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = append(r.stopped, key)
	return nil
}

// shellLauncher builds a recognizable pane command and counts the ids it was asked for.
type shellLauncher struct{ ids []string }

func (l *shellLauncher) ShellArgv(id string) ([]string, error) {
	l.ids = append(l.ids, id)
	return []string{"/usr/bin/env", "-i", "BREANS_WORK_SHELL=" + id}, nil
}

func newShellSessions(t *testing.T, src *shellSource, verified bool) (*WorkSessions, *shellRuntime, *shellLauncher) {
	t.Helper()
	root, folder := t.TempDir(), filepath.Join(t.TempDir(), "folder")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	src.path = resolved
	rt, launcher := &shellRuntime{}, &shellLauncher{}
	host := &WorkHost{Source: src, Rules: FolderRules{Home: t.TempDir(), UID: os.Getuid(), SystemRoots: []string{"/etc"}}, ProbeRoot: t.TempDir()}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: rt, Launcher: taskEchoLauncher{}, Link: nilLink{}, Root: root, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Shells: &ShellSupport{Host: host, Launcher: launcher, Verified: func(context.Context) bool { return verified }},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m, rt, launcher
}

func shellArgs(generation int64) ws1.ShellStartArgs {
	return ws1.ShellStartArgs{ConversationID: "c1", SessionID: "11111111-1111-1111-1111-111111111111", Key: "a1b2c3d4e5f6a7b9", WorkID: "work-1", ContainerID: "container-1", FolderGeneration: generation}
}

// TestShellStartResolvesTheFolderByTheContainerNotByTheWorkID checks that the computer asks its core for the folder by the container of the
// work's registration, as Core binds it, and never by the work id, which is another id: it fails on the code that passed the work id.
func TestShellStartResolvesTheFolderByTheContainerNotByTheWorkID(t *testing.T) {
	t.Parallel()
	src := &shellSource{mode: workbridgev1.WorkspaceWrite, generation: 2}
	m, _, _ := newShellSessions(t, src, true)
	if reason := m.startShell(t.Context(), shellArgs(2)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if len(src.asked) < 2 {
		t.Fatalf("the folder was read %d times, want the start and the check after it", len(src.asked))
	}
	for _, id := range src.asked {
		if id != "container-1" {
			t.Fatalf("the folder was resolved by %q, want the container container-1 (the work id is work-1)", id)
		}
	}
	src.asked = nil
	m.watchShellsOnce(t.Context())
	if len(src.asked) != 1 || src.asked[0] != "container-1" {
		t.Fatalf("the watch of the live shell resolved the folder by %v, want the container", src.asked)
	}
	args := shellArgs(2)
	args.ContainerID = ""
	args.Key = "a1b2c3d4e5f6a7ba"
	if reason := m.startShell(t.Context(), args); reason != "invalid_args" {
		t.Fatalf("a start without the container = %q, want invalid_args", reason)
	}
}

// TestShellStartReadsTheFolderFromTheCoreWhateverTheModeOfTheFolder checks that the path comes from the computer's own binding, that the pane is
// the one the launcher built (the owner's shell, no sandbox) and that the mode of the folder, read or write, does not change it.
func TestShellStartReadsTheFolderFromTheCoreWhateverTheModeOfTheFolder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite} {
		src := &shellSource{mode: mode, generation: 4}
		m, rt, launcher := newShellSessions(t, src, true)
		if reason := m.startShell(t.Context(), shellArgs(4)); reason != "" {
			t.Fatalf("mode %s: start refused: %s", mode, reason)
		}
		if len(rt.started) != 1 || rt.started[0].Dir != src.path || rt.started[0].Argv[1] != "-i" {
			t.Fatalf("mode %s: the pane did not start in the core's folder with the launcher's command: %+v", mode, rt.started)
		}
		if len(launcher.ids) != 1 || launcher.ids[0] != shellArgs(4).SessionID {
			t.Fatalf("mode %s: the launcher was asked for %v", mode, launcher.ids)
		}
		if len(rt.started[0].Env) != 0 {
			t.Fatalf("the pane gets no environment of the program: %v", rt.started[0].Env)
		}
		if !m.isShell(shellArgs(4).Key) {
			t.Fatal("the shell is not kept")
		}
	}
}

// TestShellStartRefusals checks the refusals before a pane exists: no verified capability, an id missing, a generation the command did not
// expect, and a work without a folder.
func TestShellStartRefusals(t *testing.T) {
	t.Parallel()
	src := &shellSource{mode: workbridgev1.WorkspaceRead, generation: 4}
	if m, rt, _ := newShellSessions(t, src, false); m.startShell(t.Context(), shellArgs(4)) != reasonShellCapability || len(rt.started) != 0 {
		t.Fatal("an unverified terminal must not start")
	}
	m, rt, _ := newShellSessions(t, src, true)
	noWork := shellArgs(4)
	noWork.WorkID = ""
	if m.startShell(t.Context(), noWork) != "invalid_args" {
		t.Fatal("a start without the work must be refused")
	}
	if got := m.startShell(t.Context(), shellArgs(3)); got != reasonShellGeneration || len(rt.started) != 0 {
		t.Fatalf("a command of another generation = %q, want generation_changed before any pane", got)
	}
	none := &shellSource{mode: workbridgev1.WorkspaceNone}
	m2, rt2, _ := newShellSessions(t, none, true)
	if got := m2.startShell(t.Context(), shellArgs(0)); got != reasonShellWorkspace || len(rt2.started) != 0 {
		t.Fatalf("a work without a folder = %q, want workspace_unavailable", got)
	}
}

// TestShellStartStopsAPaneWhoseFolderMovedWhileItStarted is the race of a folder change and a start: the binding read after the pane was
// created is not the one it was created for, so the pane is stopped at once and the start is refused.
func TestShellStartStopsAPaneWhoseFolderMovedWhileItStarted(t *testing.T) {
	t.Parallel()
	src := &shellSource{mode: workbridgev1.WorkspaceRead, generation: 4}
	m, rt, _ := newShellSessions(t, src, true)
	src.onRead = func(n int) {
		if n == 1 {
			src.rebind() // between the first reading and the second the folder is bound again
		}
	}
	if got := m.startShell(t.Context(), shellArgs(0)); got != reasonShellGeneration {
		t.Fatalf("start = %q, want generation_changed", got)
	}
	if len(rt.stopped) != 1 || rt.stopped[0] != shellArgs(0).Key || m.isShell(shellArgs(0).Key) {
		t.Fatalf("the pane of the old folder must be stopped and forgotten: stopped=%v", rt.stopped)
	}
}

// TestShellIsStoppedWhenTheFolderChangesUnderALiveShell checks the look at the live shells: a folder change stops the shell and a
// steady binding leaves it; the state survives a restart of the program (a new WorkSessions reads it).
func TestShellIsStoppedWhenTheFolderChangesUnderALiveShell(t *testing.T) {
	t.Parallel()
	src := &shellSource{mode: workbridgev1.WorkspaceWrite, generation: 2}
	m, rt, _ := newShellSessions(t, src, true)
	if reason := m.startShell(t.Context(), shellArgs(2)); reason != "" {
		t.Fatal(reason)
	}
	m.watchShellsOnce(t.Context())
	if len(rt.stopped) != 0 {
		t.Fatalf("a steady binding stopped the shell: %v", rt.stopped)
	}
	restarted, err := NewWorkSessions(m.cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	restarted.loadShells()
	if !restarted.isShell(shellArgs(2).Key) {
		t.Fatal("a restarted program does not know the shell it left")
	}
	src.rebind()
	restarted.watchShellsOnce(t.Context())
	if restarted.isShell(shellArgs(2).Key) {
		t.Fatal("the shell of the old folder is kept after the change")
	}
}

// verdictProber answers the probe like a terminal that works, or with one check wrong.
type verdictProber struct{ wrong string }

func (p verdictProber) ProbeShell(_ context.Context, spec ports.ShellProbeSpec) (ports.ShellProbeResult, error) {
	v := map[string]string{
		"tty": "yes", "cwd": spec.Dir, "home": spec.Home, "mark": spec.ID, "secret_env": "0", "write_folder": "allowed",
		"ctrlc": "returned", "ctrlz_stopped": "T", "fg_finished": "0",
	}
	if p.wrong != "" {
		v[p.wrong] = "wrong"
	}
	if p.wrong != "write_folder" {
		if err := os.WriteFile(filepath.Join(spec.Dir, "probe-new"), []byte("x\n"), 0o600); err != nil {
			return ports.ShellProbeResult{}, err
		}
	}
	return ports.ShellProbeResult{Verdicts: v}, nil
}

// TestTheTerminalCapabilityFollowsTheProbeAndNeedsNoCLI checks that work_shell_v1 is announced exactly while the probe passed, on a worker
// that has no executor at all, and that a failed check, a missing backend or a probe that could not run withdraw it.
func TestTheTerminalCapabilityFollowsTheProbeAndNeedsNoCLI(t *testing.T) {
	t.Parallel()
	launcher := &shellLauncher{}
	home := func() (string, error) { return "/home/owner", nil }
	for name, tc := range map[string]struct {
		backend *ShellProbeBackend
		want    bool
	}{
		"passes":        {&ShellProbeBackend{Prober: verdictProber{}, Launcher: launcher, Home: home}, true},
		"a check fails": {&ShellProbeBackend{Prober: verdictProber{wrong: "secret_env"}, Launcher: launcher, Home: home}, false},
		"write fails":   {&ShellProbeBackend{Prober: verdictProber{wrong: "write_folder"}, Launcher: launcher, Home: home}, false},
		"no backend":    {nil, false},
		"no launcher":   {&ShellProbeBackend{Prober: verdictProber{}, Home: home}, false},
	} {
		w := &Worker{cfg: Config{Work: &WorkHost{ProbeRoot: t.TempDir(), Shell: tc.backend}}, log: slog.New(slog.DiscardHandler)}
		w.probeShell(t.Context())
		if got := slices.Contains(w.withWorkCore(nil), workbridgev1.CapabilityWorkShellV1); got != tc.want {
			t.Fatalf("%s: announced = %v, want %v", name, got, tc.want)
		}
		if w.ShellVerified(t.Context()) != tc.want {
			t.Fatalf("%s: ShellVerified disagrees with the announcement", name)
		}
	}
}
