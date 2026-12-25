package agentlauncher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// requireNativeIsolation skips a test that calls WorkSessions.Wrap when the host lacks the
// native isolation that Wrap needs. It runs the readiness query that Wrap runs, on the
// production sudo and launcher paths, so the skip holds exactly when that readiness is
// unavailable (macOS, or a Linux host without the root launcher).
func requireNativeIsolation(t *testing.T) {
	t.Helper()
	production := New(Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch"})
	err := production.NativeProductToolsReady(context.Background())
	if errors.Is(err, ports.ErrNativeIsolationUnavailable) {
		t.Skip("work session wrap needs the native isolation readiness of a Linux host with the root launcher")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestWorkSessionRunsAsTheKeyedUnitOfTheAgentUser pins the command of an
// isolated work session: the root launcher's run verb with the session key
// as the unit turn, the session mode and only allow-listed environment. The launcher itself
// (systemd unit, cgroup kill) runs only on the Linux host and is not run here.
func TestWorkSessionRunsAsTheKeyedUnitOfTheAgentUser(t *testing.T) {
	requireNativeIsolation(t)
	t.Parallel()
	w := WorkSessions{L: New(Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: "/state/sessions"})}
	key := "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	argv, env, err := w.Wrap(key, ports.Process{Argv: []string{"/usr/bin/codex", "-s", "read-only"}, Env: []string{"PATH=/x", "HOME=/state/sessions/k/home", "CODEX_HOME=/run/c"}, Dir: "/state/sessions/k/work"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/sudo", "-n", "/usr/local/lib/threads-agent/launch", "run", "--turn", key, "--dir", "/state/sessions/k/work", "--rss-kb", "2097152",
		// The fixed session mode: /proc visible, the agent then the shell (owner, 5 Oct 2026).
		"--mode", "session", "--env", "HOME=/state/sessions/k/home", "--env", "CODEX_HOME=/run/c", "--", "/usr/bin/codex", "-s", "read-only",
	}
	if !slices.Equal(argv, want) || !slices.Equal(env, []string{"PATH=/usr/bin:/bin"}) {
		t.Fatalf("argv = %v env = %v", argv, env)
	}
	if _, _, err := w.Wrap(key, ports.Process{Argv: []string{"/usr/bin/codex", "x"}, Env: []string{"HOST_ORCH_KEY=secret"}}, nil); err == nil {
		t.Fatal("a service key reached the agent unit")
	}
}

// TestCodexWorkSessionWithALoginBindAsksForTheBoundFile pins the launcher call of a Codex session
// that keeps its own CLI folder (IMPL-059 B2b): the principal, --login-bind codex, HOME and
// CODEX_HOME inside the session tree, and the kept directories of the session journal tree as
// --journal after the fixed session mode. A HOME or CLI folder outside the session tree, a
// provider other than Codex and a bind without a principal are refused.
func TestCodexWorkSessionWithALoginBindAsksForTheBoundFile(t *testing.T) {
	t.Parallel()
	w := WorkSessions{L: New(Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: "/state/sessions"})}
	key := "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	home, cli := "/state/sessions/k/home", "/state/sessions/k/home/.codex"
	process := ports.Process{
		Argv: []string{"/usr/bin/codex", "-s", "read-only"}, Dir: "/state/sessions/k/work", Principal: "viena-codex", LoginBind: "codex",
		Env: []string{"PATH=/x", "HOME=" + home, "CODEX_HOME=" + cli},
	}
	kept := []string{"/state/work-state/journals/k/sessions", "/state/work-state/journals/k/packages", "/state/work-state/journals/k/.local"}
	// Command is the part of the call that does not depend on the host's native isolation.
	argv, _, err := w.L.Command(process, key, workSessionRSSKB)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/sudo", "-n", "/usr/local/lib/threads-agent/launch", "run", "--turn", key, "--dir", "/state/sessions/k/work", "--rss-kb", "2097152",
		"--principal", "viena-codex", "--login-bind", "codex",
		"--env", "HOME=" + home, "--env", "CODEX_HOME=" + cli, "--", "/usr/bin/codex", "-s", "read-only",
	}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv = %v\nwant   %v", argv, want)
	}
	for name, mutate := range map[string]func(*ports.Process){
		"HOME outside the tree": func(p *ports.Process) { p.Env = []string{"HOME=/var/lib/principals/viena-codex", "CODEX_HOME=" + cli} },
		"CLI folder outside":    func(p *ports.Process) { p.Env = []string{"HOME=" + home, "CODEX_HOME=/var/lib/principals/viena-codex"} },
		"another provider":      func(p *ports.Process) { p.LoginBind = "gemini" },
		"no principal":          func(p *ports.Process) { p.Principal = "" },
	} {
		p := process
		p.Env = slices.Clone(process.Env)
		mutate(&p)
		if _, _, err := w.L.Command(p, key, workSessionRSSKB); err == nil {
			t.Fatalf("%s: the call was built", name)
		}
	}
	// Wrap needs the native isolation readiness of a Linux host: the kept directories are
	// inserted after the fixed session mode, in order, and only from the session journal tree.
	requireNativeIsolation(t)
	wrapped, env, err := w.Wrap(key, process, kept)
	if err != nil {
		t.Fatal(err)
	}
	wantWrapped := slices.Concat(want[:10], []string{"--mode", "session", "--journal", kept[0], "--journal", kept[1], "--journal", kept[2]}, want[10:])
	if !slices.Equal(wrapped, wantWrapped) || !slices.Equal(env, []string{"PATH=/usr/bin:/bin"}) {
		t.Fatalf("wrapped = %v\nwant    %v\nenv = %v", wrapped, wantWrapped, env)
	}
	if _, _, err := w.Wrap(key, process, []string{"/state/sessions/k/journal/sessions"}); err == nil {
		t.Fatal("a kept directory outside the session journal tree was accepted")
	}
}

// TestWorkSessionStopKillsTheUnitThenConsumesTheCompletionProof: the host may
// consume the root completion proof only once, and the login folder is never copied.
func TestWorkSessionStopKillsTheUnitThenConsumesTheCompletionProof(t *testing.T) {
	requireNativeIsolation(t)
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	sudo := filepath.Join(dir, "sudo")
	// The fake answers the readiness query that Wrap runs, without logging it, so the call log
	// holds only the launcher calls of Stop. The host gate above decides whether this runs.
	// printf, not echo: a first argument such as -n is an echo flag in dash and would glue the log lines.
	script := "#!/bin/sh\ncase \"$*\" in *native-product-tools-ready*) echo breans-native-ready-v1; exit 0;; esac\nprintf '%s\\n' \"$*\" >> " + log + "\n"
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	key := "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	w := WorkSessions{L: New(Config{Sudo: sudo, Launcher: "/launch", Sessions: "/s"})}
	if _, _, err := w.Wrap(key, ports.Process{Argv: []string{"/usr/bin/codex"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.Stop(key); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-n /launch signal --turn " + key + " TERM", "-n /launch signal --turn " + key + " KILL", "-n /launch complete --turn " + key}
	if got := strings.Split(strings.TrimSpace(string(raw)), "\n"); !slices.Equal(got, want) {
		t.Fatalf("launcher calls = %q, want %q", got, want)
	}
}

// TestWorkSessionStopReturnsAFailedProofAndRetries: a failing `complete` is an
// error that names the unit and can be asked for again until it succeeds. The proof
// is asked for whatever process started the unit, so a session that outlived a restart
// of the host worker is proven too; a turn without a record is proven by its absence.
func TestWorkSessionStopReturnsAFailedProofAndRetries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mode := filepath.Join(dir, "mode")
	sudo := filepath.Join(dir, "sudo")
	// The fake launcher answers `complete` by the content of the mode file:
	// "fail" exits 1, "absent" exits 127 (no record), otherwise 0.
	script := "#!/bin/sh\n[ \"$3\" = complete ] || exit 0\ncase \"$(cat " + mode + ")\" in fail) exit 1;; absent) exit 127;; esac\n"
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	set := func(v string) {
		t.Helper()
		if err := os.WriteFile(mode, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := WorkSessions{L: New(Config{Sudo: sudo, Launcher: "/launch", Sessions: "/s"})}
	key := "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	set("fail")
	err := w.Stop(key)
	if !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("failed completion = %v, want ErrCredentialRecovery", err)
	}
	if turns := ports.UnprovenTurns(err); !slices.Equal(turns, []string{key}) {
		t.Fatalf("the error must name the unit whose stop is not proven: %v", turns)
	}
	if err := w.L.Recover(key); !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("recover while the proof is still refused = %v", err)
	}
	set("ok")
	if err := w.L.Recover(key); err != nil {
		t.Fatalf("recover after the proof is available = %v", err)
	}
	if err := w.Stop(key); err != nil {
		t.Fatalf("retry after the proof is available = %v", err)
	}
	// Stopped before the launcher dispatched: no record, no unit, nothing to prove.
	set("absent")
	if err := w.Stop(key); err != nil {
		t.Fatalf("a turn without a record = %v, want nil", err)
	}
}

// TestLoginAccessIsOneBoundedLauncherCall: Normalize runs the launcher's login-access
// verb with the principal and, for a candidate, the candidate; a refusal is an error.
func TestLoginAccessIsOneBoundedLauncherCall(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	sudo := filepath.Join(dir, "sudo")
	// printf, not echo: the first argument is -n and dash's echo would read it as a flag.
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+log+"\n[ \"$5\" = refuse ] && { echo 'launch: login-access depth bound exceeded' >&2; exit 126; }\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: "/s"})
	ctx := context.Background()
	candidate := "login-0123456789abcdef0123456789abcdef"
	if err := l.Normalize(ctx, "viena-codex", ""); err != nil {
		t.Fatal(err)
	}
	if err := l.Normalize(ctx, "viena-codex", candidate); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(log)
	want := []string{"-n /launch login-access --principal viena-codex", "-n /launch login-access --principal viena-codex --candidate " + candidate}
	if got := strings.Split(strings.TrimSpace(string(raw)), "\n"); !slices.Equal(got, want) {
		t.Fatalf("launcher calls = %q, want %q", got, want)
	}
	if err := l.Normalize(ctx, "", ""); err == nil {
		t.Fatal("a call without a principal must not reach the launcher")
	}
	err := l.Normalize(ctx, "refuse", "")
	if err == nil {
		t.Fatal("a refusal must be an error")
	}
	// The launcher's own refusal line names the cause (18.11.2026: an activation failed with no cause in the log).
	if want := "agent isolation: login access refused (exit 126: login-access depth bound exceeded)"; err.Error() != want {
		t.Fatalf("refusal = %q, want %q", err, want)
	}
}

// TestWorkSessionBindsOnlyItsSessionJournal: the session journal directory
// travels as --journal and must be one of the session journal tree.
func TestWorkSessionBindsOnlyItsSessionJournal(t *testing.T) {
	requireNativeIsolation(t)
	t.Parallel()
	w := WorkSessions{L: New(Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: "/state/sessions"})}
	key := "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	journal := "/state/work-state/journals/a1b2c3d4e5f6a7b8/sessions"
	packages := "/state/work-state/journals/a1b2c3d4e5f6a7b8/packages"
	argv, _, err := w.Wrap(key, ports.Process{Argv: []string{"/usr/bin/codex"}, Env: []string{"CODEX_HOME=/run/c"}, Dir: "/state/sessions/k/work"}, []string{journal, packages})
	if err != nil {
		t.Fatal(err)
	}
	at := slices.Index(argv, "--mode")
	if at < 0 || !slices.Equal(argv[at:at+6], []string{"--mode", "session", "--journal", journal, "--journal", packages}) {
		t.Fatalf("argv = %v", argv)
	}
	for _, bad := range []string{"/state/sessions/k/home", "/etc/passwd", "relative/journal", "/state/work-state/journals/../x/sessions/deeper"} {
		if _, _, err := w.Wrap(key, ports.Process{Argv: []string{"/usr/bin/codex"}}, []string{bad}); err == nil {
			t.Fatalf("journal %q accepted", bad)
		}
	}
}

// TestLoginStoreContractIsTheV3LauncherLine: the host accepts only the launcher's exact v3
// contract line (breans-login-store-v3); an older launcher (no such command, or another output,
// the v1 line included) and a launcher that refuses the layout are both "not provisioned".
func TestLoginStoreContractIsTheV3LauncherLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mode := filepath.Join(dir, "mode")
	sudo := filepath.Join(dir, "sudo")
	// $3 is the verb: only login-store-contract answers; the mode file chooses the answer.
	script := "#!/bin/sh\n[ \"$3\" = login-store-contract ] || exit 2\ncase \"$(cat " + mode + ")\" in old) echo 'launch: unknown mode' >&2; exit 126;; other) echo breans-product-tools-v3;; v1) echo breans-login-store-v1;; *) echo breans-login-store-v3;; esac\n"
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: "/s"})
	for value, ok := range map[string]bool{"ok": true, "old": false, "other": false, "v1": false} {
		if err := os.WriteFile(mode, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := l.LoginStoreContract(context.Background()); (err == nil) != ok {
			t.Fatalf("launcher answer %q: contract error = %v, want ok=%v", value, err, ok)
		}
	}
}
