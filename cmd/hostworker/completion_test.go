package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// This is the real processRunner/session consumer with a synthetic root-launcher
// acknowledgement. The root-side signal/FD proofs run in launcher_fault_test.py;
// a provisioned Linux/systemd smoke is a separate capability gate.
func fixtureIsolation(t *testing.T, ack bool) (isolation *agentlauncher.Launcher, callsPath string) {
	t.Helper()
	dir := t.TempDir()
	sudo, launcher, calls := filepath.Join(dir, "sudo"), filepath.Join(dir, "launcher"), filepath.Join(dir, "complete-calls")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	status := "0"
	if !ack {
		status = "126"
	}
	script := "#!/bin/sh\ncase \"$1\" in\nrun) printf 'synthetic-output\\n'; case \"$*\" in *app-server*) exec /bin/sleep 30;; esac;;\nsignal) exit 0;;\ncomplete) printf '%s\\n' \"$3\" >> '" + calls + "'; exit " + status + ";;\n*) exit 126;;\nesac\n"
	if err := os.WriteFile(launcher, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return agentlauncher.New(agentlauncher.Config{Sudo: sudo, Launcher: launcher}), calls
}

func TestProcessRunnerRequiresRootCompletionBeforeReturningOutput(t *testing.T) {
	for _, ack := range []bool{false, true} {
		iso, calls := fixtureIsolation(t, ack)
		out, err := (processRunner{isolation: iso}).Run(context.Background(), ports.Process{Argv: []string{"/bin/sh", "--version"}})
		if ack {
			if err != nil || string(out) != "synthetic-output\n" {
				t.Fatalf("known completion: %q %v", out, err)
			}
		} else if len(out) != 0 || !errors.Is(err, ports.ErrCredentialRecovery) {
			t.Fatalf("unknown completion returned output: %q %v", out, err)
		}
		raw, err := os.ReadFile(calls)
		if err != nil || len(strings.Fields(string(raw))) != 1 {
			t.Fatalf("root completion not consumed: %q %v", raw, err)
		}
	}
}

func TestInteractiveKillAndTimeoutRequireOneCheckedCompletion(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		iso, calls := fixtureIsolation(t, false)
		ctx, cancel := context.WithCancel(context.Background())
		session, err := (processRunner{isolation: iso}).Start(ctx, ports.Process{Argv: []string{"/bin/sh", "app-server"}, Grace: 20 * time.Millisecond})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		// The first line says the fixture runs; only then is the deadline armed. A deadline set before
		// the start can expire while the launcher is still starting, so the session never prints. A
		// closed Lines channel is no line at all and fails here instead of passing without a session.
		select {
		case line, open := <-session.Lines():
			if !open || line != "synthetic-output" {
				cancel()
				t.Fatalf("fixture output %q (open %v), want its first line", line, open)
			}
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatal("fixture did not start")
		}
		if timeout {
			// The deadline cancels the session's context, as a run's deadline would. AfterFunc arms it
			// because the session is already bound to ctx.
			time.AfterFunc(100*time.Millisecond, cancel)
			<-ctx.Done()
		}
		session.Kill()
		cancel()
		finalizer, ok := session.(ports.SessionFinalizer)
		if !ok || !errors.Is(finalizer.Finalize(), ports.ErrCredentialRecovery) {
			t.Fatal("Kill/timeout lost completion failure")
		}
		session.Kill()
		if !errors.Is(finalizer.Finalize(), ports.ErrCredentialRecovery) {
			t.Fatal("repeated cleanup manufactured success")
		}
		raw, err := os.ReadFile(calls)
		if err != nil || len(strings.Fields(string(raw))) != 1 {
			t.Fatalf("completion replayed: %q %v", raw, err)
		}
	}
}

func TestCodexLoginVerificationWaitsForActualSessionKillCompletion(t *testing.T) {
	for _, ack := range []bool{false, true} {
		iso, calls := fixtureIsolation(t, ack)
		launcherPath := filepath.Join(filepath.Dir(calls), "launcher")
		raw, err := os.ReadFile(launcherPath)
		if err != nil {
			t.Fatal(err)
		}
		rpc := `{"id":1,"result":{}}
{"id":2,"result":{"loginId":"synthetic-login","authUrl":"https://auth.openai.com/oauth/authorize?state=synthetic-state&redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback"}}
{"method":"account/login/completed","params":{"loginId":"synthetic-login","success":true}}`
		script := strings.Replace(string(raw), "printf 'synthetic-output\\n'", "printf '%s\\n' '"+rpc+"'", 1)
		if script == string(raw) {
			t.Fatal("login fixture replacement missing")
		}
		if err := os.WriteFile(launcherPath, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		runner := processRunner{isolation: iso}
		login := codexcli.NewLogin(codexcli.LoginConfig{Bin: "/bin/sh", Runner: runner, Sessions: runner, Timeout: 2 * time.Second, Grace: 20 * time.Millisecond})
		result, err := login.Login(context.Background(), t.TempDir(), func(ports.LoginChallenge) {}, nil)
		if ack {
			if err != nil || !result.Verified {
				t.Fatalf("confirmed cleanup: %+v %v", result, err)
			}
		} else if result.Verified || !errors.Is(err, ports.ErrCredentialRecovery) {
			t.Fatalf("cleanup unknown but login accepted: %+v %v", result, err)
		}
		proof, err := os.ReadFile(calls)
		if err != nil || len(strings.Fields(string(proof))) != 1 {
			t.Fatalf("login Kill did not consume proof once: %q %v", proof, err)
		}
	}
}

func TestIsolatedAppServerKeepsProtectedStdin(t *testing.T) {
	iso, calls := fixtureIsolation(t, true)
	launcher := filepath.Join(filepath.Dir(calls), "launcher")
	if err := os.WriteFile(launcher, []byte(`#!/bin/sh
case "$1" in
run) IFS= read -r line && printf '%s\n' "$line" && IFS= read -r ack;;
complete) exit 0;;
*) exit 126;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := (processRunner{isolation: iso}).Start(ctx, ports.Process{Argv: []string{"/bin/sh", "app-server"}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Kill()
	writer, ok := session.(ports.SessionDeadlineWriter)
	if !ok || !writer.SupportsWriteDeadline() {
		t.Fatal("isolated app-server lost protected stdin")
	}
	if n, err := writer.WriteLineUntil("expired", time.Now().Add(-time.Second)); n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired write: %d, %v", n, err)
	}
	if n, err := writer.WriteLineUntil("allowed", time.Now().Add(time.Second)); n != len("allowed\n") || err != nil {
		t.Fatalf("protected write: %d, %v", n, err)
	}
	if line := <-session.Lines(); line != "allowed" {
		t.Fatalf("unexpected input %q", line)
	}
	// Keep the child alive until the scanner has consumed its output.
	if _, err := writer.WriteLineUntil("ack", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := session.Wait(); err != nil {
		t.Fatal(err)
	}
}
