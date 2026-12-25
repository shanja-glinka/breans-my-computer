package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// TestMain lets this test binary stand in for the host binary inside a
// session pane: the fake agent, the agent-then-shell wrapper and `agent`.
// It also points HOME at a fresh temporary directory for the whole run, so that no test reaches the owner's real home
// (IMPL-084 phase 5).
func TestMain(m *testing.M) {
	if code, ok := worksession.Subcommand(os.Args); ok {
		os.Exit(code)
	}
	home, err := os.MkdirTemp("", "hostworker-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostworker tests: no temporary home:", err)
		os.Exit(1)
	}
	// A test that runs the go command keeps the caches of the machine: under the temporary home it would download every module
	// again, read-only, and the directory could not be removed.
	if out, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output(); err == nil {
		if dirs := strings.Split(strings.TrimSpace(string(out)), "\n"); len(dirs) == 2 {
			_ = os.Setenv("GOMODCACHE", dirs[0])
			_ = os.Setenv("GOCACHE", dirs[1])
		}
	}
	if err := os.Setenv("HOME", home); err != nil {
		fmt.Fprintln(os.Stderr, "hostworker tests: cannot set HOME:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
