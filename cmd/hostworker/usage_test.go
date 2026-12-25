package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// probeFixture is a launcher whose run verb logs its argv and prints a synthetic answer, and whose
// complete verb acknowledges (or refuses) the proof of one turn.
type probeFixture struct {
	isolation *agentlauncher.Launcher
	sessions  string
	calls     string
	runs      string
	cleanups  string
}

func newProbeFixture(t *testing.T, ack bool) probeFixture {
	t.Helper()
	dir := t.TempDir()
	f := probeFixture{sessions: filepath.Join(dir, "sessions"), calls: filepath.Join(dir, "complete-calls"), runs: filepath.Join(dir, "runs"), cleanups: filepath.Join(dir, "cleanups")}
	if err := os.Mkdir(f.sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	sudo, launcher := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	status := "0"
	if !ack {
		status = "126"
	}
	script := "#!/bin/sh\ncase \"$1\" in\nrun) printf '%s\\n' \"$*\" >> '" + f.runs + "'; printf 'synthetic-output\\n';;\nsignal) exit 0;;\ncomplete) printf '%s\\n' \"$3\" >> '" + f.calls + "'; exit " + status + ";;\n" +
		"cleanup-root) printf '%s\\n' \"$*\" >> '" + f.cleanups + "'; rm -rf \"$5\";;\n*) exit 126;;\nesac\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.isolation = agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: launcher, Sessions: f.sessions})
	return f
}

// probeLogin is the host's login bind for a probe: it records the CLI folder it made and
// answers the substitution check as told.
type probeLogin struct {
	mu       sync.Mutex
	verify   error
	verified int
	folders  []string
	trusted  [][]string
}

func (p *probeLogin) VerifyLogin(context.Context, string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.verified++
	return p.verify
}

func (p *probeLogin) PrepareCLIFolder(_ context.Context, _, _, path string, trusted []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.folders, p.trusted = append(p.folders, path), append(p.trusted, trusted)
	return os.MkdirAll(path, 0o700)
}

func (p *probeLogin) CleanupRoot(context.Context, string, string) error { return nil }

var _ hostworker.LoginBinder = (*probeLogin)(nil)

// The quota probe answers only after the same root completion proof a turn needs,
// and an unproven completion is ErrCredentialRecovery, so the probe never reports a quota.
func TestUsageProbeAnswersOnlyAfterItsTurnCompletes(t *testing.T) {
	home := "/var/lib/threads-agent/principals/viena-codex"
	for _, ack := range []bool{false, true} {
		f := newProbeFixture(t, ack)
		out, err := usageProbe(f.isolation, &probeLogin{}, nil)(context.Background(), "viena-codex", "codex", home)
		if ack {
			if err != nil || string(out) != "synthetic-output\n" {
				t.Fatalf("known completion: %q %v", out, err)
			}
		} else if len(out) != 0 || !errors.Is(err, ports.ErrCredentialRecovery) {
			t.Fatalf("unknown completion answered: %q %v", out, err)
		}
		// Claude is never probed through the launcher (B2b-2): no turn is made for it.
		if out, err := usageProbe(f.isolation, &probeLogin{}, nil)(context.Background(), "viena-claude", "claude", home); err == nil || len(out) != 0 {
			t.Fatalf("a Claude probe was run: %q %v", out, err)
		}
		raw, err := os.ReadFile(f.calls)
		if err != nil || len(strings.Fields(string(raw))) != 1 {
			t.Fatalf("the probe turn must consume its own completion, and only that one: %q %v", raw, err)
		}
	}
}

// IMPL-059 B2b: a Codex probe runs in a root of its own, SESSIONS/probe-<turn>, with HOME and
// CODEX_HOME inside it and the principal's login as the bound file (--login-bind codex), never
// the principal's folder; the CLI folder is made and seeded before the run, and the root is
// removed after it.
func TestCodexProbeRunsInItsOwnProbeRootAndRemovesIt(t *testing.T) {
	f := newProbeFixture(t, true)
	login := &probeLogin{}
	const principal = "viena-codex"
	out, err := usageProbe(f.isolation, login, nil)(context.Background(), principal, "codex", "/var/lib/threads-agent/principals/"+principal)
	if err != nil || string(out) != "synthetic-output\n" {
		t.Fatalf("probe: %q %v", out, err)
	}
	raw, err := os.ReadFile(f.runs)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Fields(strings.TrimSpace(string(raw)))
	at := slices.Index(argv, "--turn")
	if at < 0 || at+1 >= len(argv) {
		t.Fatalf("no turn in %v", argv)
	}
	root := filepath.Join(f.sessions, "probe-"+argv[at+1])
	cli := filepath.Join(root, "home", ".codex")
	for _, want := range []string{
		"--principal " + principal, "--login-bind codex", "--env HOME=" + filepath.Join(root, "home"), "--env CODEX_HOME=" + cli,
		"-- " + agentlauncher.UsageProbe + " --codex-home " + cli,
	} {
		if !strings.Contains(strings.Join(argv, " "), want) {
			t.Fatalf("argv lacks %q: %v", want, argv)
		}
	}
	if strings.Contains(string(raw), "principals/") {
		t.Fatalf("the probe was given the principal's folder: %v", argv)
	}
	if login.verified != 0 || !slices.Equal(login.folders, []string{cli}) {
		t.Fatalf("substitution checks %d, CLI folders %v; the probe makes no check under the folder hold and has its own folder", login.verified, login.folders)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the probe root survived the run: %v", err)
	}
	// The root went through the launcher's cleanup-root verb, with the unit id and the root path.
	calls, err := os.ReadFile(f.cleanups)
	if want := "cleanup-root --turn " + argv[at+1] + " --path " + root; err != nil || strings.TrimSpace(string(calls)) != want {
		t.Fatalf("cleanup calls %q (%v), want %q", calls, err, want)
	}
}

// No login bind at all is a refusal, never the old form with the principal's folder.
func TestCodexProbeIsRefusedWithoutTheLoginBind(t *testing.T) {
	f := newProbeFixture(t, true)
	if _, err := usageProbe(f.isolation, nil, nil)(context.Background(), "viena-codex", "codex", ""); err == nil {
		t.Fatal("a Codex probe ran without the login bind")
	}
	if _, err := os.Stat(f.runs); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a probe ran: %v", err)
	}
}

// A probe whose end the launcher cannot prove keeps its root for the startup sweep: its unit may
// still run, and no cleanup is asked of the launcher for it.
func TestCodexProbeWithAnUnprovenEndKeepsItsRoot(t *testing.T) {
	f := newProbeFixture(t, false)
	_, err := usageProbe(f.isolation, &probeLogin{}, nil)(context.Background(), "viena-codex", "codex", "")
	if !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("probe = %v, want ErrCredentialRecovery", err)
	}
	if entries, _ := os.ReadDir(f.sessions); len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "probe-") {
		t.Fatalf("roots after an unproven end: %v", entries)
	}
	if _, err := os.Stat(f.cleanups); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unproven probe was cleaned up: %v", err)
	}
}
