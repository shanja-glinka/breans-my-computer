package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
)

// TestAgentIsolationCancelEndsTheAgentTree runs only on a provisioned Linux
// host with systemd (provision.sh agent) as the host worker's user:
// HOSTWORKER_ISOLATION_E2E=<state root>, HOSTWORKER_ISOLATION_CLI=<pinned
// CLI> and HOSTWORKER_ISOLATION_ARGS=<space-separated args that keep it
// running without a model call>, e.g. "app-server" for codex.
func TestAgentIsolationCancelEndsTheAgentTree(t *testing.T) {
	state, cli := os.Getenv("HOSTWORKER_ISOLATION_E2E"), os.Getenv("HOSTWORKER_ISOLATION_CLI")
	if state == "" || cli == "" {
		t.Skip("needs a provisioned isolation host")
	}
	iso := agentlauncher.New(agentlauncher.Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: filepath.Join(state, "sessions")})
	work := filepath.Join(state, "sessions", "e2e", "work")
	home := filepath.Join(state, "sessions", "e2e", "home")
	for _, dir := range []string{work, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + home}
	out, err := processRunner{isolation: iso}.Run(context.Background(), ports.Process{Argv: []string{cli, "--version"}, Env: env, Dir: work, Grace: time.Second})
	if err != nil || len(out) == 0 {
		t.Fatalf("isolated run: %q %v", out, err)
	}
	t.Logf("isolated --version: %s", out)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	args := append([]string{cli}, strings.Fields(os.Getenv("HOSTWORKER_ISOLATION_ARGS"))...)
	_, err = processRunner{isolation: iso}.Run(ctx, ports.Process{Argv: args, Env: env, Dir: work, Grace: time.Second})
	if err == nil || time.Since(started) > 15*time.Second {
		t.Fatalf("cancelled isolated run: err %v after %v", err, time.Since(started))
	}
	time.Sleep(500 * time.Millisecond)
	if out, _ := exec.Command("pgrep", "-u", "threads-agent").Output(); len(out) > 0 {
		t.Fatalf("agent processes survived cancellation: %s", out)
	}
}
